package v6core

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

type Options struct {
	BinPath                 string
	StateDir                string
	TrafficFlushIntervalSec int
	Logger                  *slog.Logger
	ProbeABI                bool
	ProbeABISet             bool
	CertResolver            CertResolver
	LookupIPv4              func(ctx context.Context, host string) ([]net.IP, error)
	ParentDeathFD           bool
	ParentDeathFDSet        bool
	Workers                 string
	PinWorkers              bool
	PinWorkersSet           bool
	NumCPU                  func() int
}
type Engine struct {
	opts         Options
	workersCfg   WorkersConfig
	logger       *slog.Logger
	root         string
	mu           sync.Mutex
	applyMu      sync.Mutex
	started      bool
	stopping     bool
	ctx          context.Context
	cancel       context.CancelFunc
	inbounds     map[string]*inboundState
	carryPending map[string]map[uint64]core.UserTraffic
	certStop     chan struct{}
	certDone     chan struct{}
	certSource   core.CertSource
	nextInst     uint64
}
type inboundState struct {
	tag             string
	cfg             *core.InboundConfig
	routing         *core.Routing
	spec            *TranslatedInbound
	dir             string
	users           map[string]core.User
	byID            map[int64]core.User
	usersRaw        []byte
	resolved        *ResolvedCert
	certSource      string
	realityFallback string
	process         *childProcess
	epoch           uint64
	stopping        bool

	lastSeen      map[uint64]seenTraffic
	ended         map[uint64]uint64
	pending       map[uint64]core.UserTraffic
	online        map[int64][]string
	trafficSeq    uint64
	onlineSeq     uint64
	trafficNotify chan uint64
	onlineNotify  chan uint64
	reloadNotify  chan reloadResult
	reloadMu      sync.Mutex

	workerDecision     WorkerDecision
	lastSeenBySource   map[string]map[uint64]seenTraffic
	endedBySource      map[string]map[uint64]uint64
	anonSlots          map[uint64][]anonTrafficSlot
	trafficRecvSeq     uint64
	onlineRecvSeq      uint64
	onlineBySource     map[string]map[int64]map[string]struct{}
	onlineCollecting   bool
	onlineCollectCount int
	onlineCollectMap   map[int64]map[string]struct{}
}
type seenTraffic struct{ gen, up, down uint64 }

type anonTrafficSlot struct {
	lastSeq  uint64
	gen      uint64
	up       uint64
	down     uint64
	endedGen uint64
	hasEnded bool
}

var certificateMonitorInterval = 60 * time.Second

func NewEngine(opts Options) *Engine {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.StateDir == "" {
		opts.StateDir = os.TempDir()
	}
	if opts.TrafficFlushIntervalSec <= 0 {
		opts.TrafficFlushIntervalSec = 1
	}
	if !opts.ProbeABISet && !opts.ProbeABI {
		opts.ProbeABI = true
	}
	if !opts.ParentDeathFDSet {
		opts.ParentDeathFD = true
	}
	if opts.NumCPU == nil {
		opts.NumCPU = runtime.NumCPU
	}
	return &Engine{opts: opts, logger: opts.Logger, root: filepath.Join(opts.StateDir, "v6core-run"), inbounds: make(map[string]*inboundState), carryPending: make(map[string]map[uint64]core.UserTraffic)}
}

func (e *Engine) Type() string { return "v6core" }

type certSourceAdapter struct{ src core.CertSource }

func (a *certSourceAdapter) Certificate(identifier string) (*tls.Certificate, bool) {
	if a == nil || a.src == nil {
		return nil, false
	}
	cert, ok := a.src.Certificate(identifier)
	if !ok || cert == nil || len(cert.Certificate) == 0 || cert.PrivateKey == nil {
		return nil, false
	}
	var certBuf, keyBuf strings.Builder
	for _, der := range cert.Certificate {
		certBuf.Write(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	if err != nil {
		return nil, false
	}
	keyBuf.Write(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}))
	pair, err := tls.X509KeyPair([]byte(certBuf.String()), []byte(keyBuf.String()))
	if err != nil {
		return nil, false
	}
	return &pair, true
}
func (e *Engine) SetCertSource(src core.CertSource) { e.mu.Lock(); e.certSource = src; e.mu.Unlock() }
func (e *Engine) certResolver() CertResolver {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.opts.CertResolver != nil {
		return e.opts.CertResolver
	}
	if e.certSource != nil {
		return &certSourceAdapter{src: e.certSource}
	}
	return nil
}
func (e *Engine) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if e.opts.BinPath == "" {
		return errors.New("v6core: BinPath is required")
	}
	workersCfg, err := ParseWorkersSpec(e.opts.Workers)
	if err != nil {
		return fmt.Errorf("v6core workers: %w", err)
	}
	workersCfg.PinWorkers = e.opts.PinWorkers
	workersCfg.PinWorkersSet = e.opts.PinWorkersSet
	info, err := os.Stat(e.opts.BinPath)
	if err != nil {
		return fmt.Errorf("v6core binary: %w", err)
	}
	if info.IsDir() {
		return fmt.Errorf("v6core binary is a directory: %s", e.opts.BinPath)
	}
	if e.opts.ProbeABI {
		if err := ProbeBinaryABI(ctx, e.opts.BinPath); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(e.root, 0700); err != nil {
		return fmt.Errorf("create v6core state: %w", err)
	}
	if err := os.Chmod(e.root, 0700); err != nil {
		return fmt.Errorf("secure v6core state: %w", err)
	}
	entries, err := os.ReadDir(e.root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(e.root, entry.Name())); err != nil {
			return fmt.Errorf("clean v6core state: %w", err)
		}
	}
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	certStop := make(chan struct{})
	certDone := make(chan struct{})
	e.ctx, e.cancel = runCtx, cancel
	e.workersCfg = workersCfg
	e.started = true
	e.stopping = false
	e.certStop = certStop
	e.certDone = certDone
	e.mu.Unlock()
	go e.certificateMonitor(runCtx, certStop, certDone)
	return nil
}

func ProbeBinaryABI(ctx context.Context, bin string) error {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, bin, "--abi-version")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("v6core ABI probe failed: %s", redactError(noopRedactor{}, err))
	}
	text := strings.TrimSpace(string(output))
	var report map[string]any
	if err := json.Unmarshal(output, &report); err == nil {
		if value, ok := report["abi_version"].(string); ok && value != "" {
			text = value
		}
	}
	if text != ExpectedABIVersion {
		return fmt.Errorf("v6core ABI mismatch: got %q, want %s", text, ExpectedABIVersion)
	}
	return nil
}
func (e *Engine) AddUsers(tag string, users []core.User) error {
	return e.updateUsers(tag, users, userUpdateAdd)
}
func (e *Engine) UpsertUsers(tag string, users []core.User) error {
	return e.updateUsers(tag, users, userUpdateUpsert)
}
func (e *Engine) DelUsers(tag string, uuids []string) error {
	e.mu.Lock()
	state := e.inbounds[tag]
	if state == nil {
		e.mu.Unlock()
		return fmt.Errorf("v6core: inbound %q not found", tag)
	}
	if state.stopping || e.stopping {
		e.mu.Unlock()
		return fmt.Errorf("v6core: inbound %q is stopping", tag)
	}
	e.mu.Unlock()
	state.reloadMu.Lock()
	defer state.reloadMu.Unlock()
	e.mu.Lock()
	if e.inbounds[tag] != state || state.stopping || e.stopping {
		e.mu.Unlock()
		return fmt.Errorf("v6core: inbound %q is stopping", tag)
	}
	nextUsers, nextByID := cloneUsers(state.users), cloneUsersByID(state.byID)
	for _, uuid := range uuids {
		if user, ok := nextUsers[uuid]; ok {
			delete(nextUsers, uuid)
			delete(nextByID, user.ID)
		}
	}
	nextList := usersFromMap(nextUsers)
	e.mu.Unlock()
	return e.reloadUsers(state, nextUsers, nextByID, nextList)
}

type userUpdateMode uint8

const (
	userUpdateAdd userUpdateMode = iota
	userUpdateUpsert
)

func mergeUserUpdate(curUsers map[string]core.User, curByID map[int64]core.User, part PartitionedUsers, mode userUpdateMode) (map[string]core.User, map[int64]core.User, []core.User) {
	nextUsers, nextByID := cloneUsers(curUsers), cloneUsersByID(curByID)
	for _, rejected := range part.Rejected {
		for uuid, old := range nextUsers {
			if old.ID == rejected.UID {
				delete(nextUsers, uuid)
				delete(nextByID, old.ID)
			}
		}
	}
	for _, user := range part.Accepted {
		if mode == userUpdateAdd {
			if _, exists := nextUsers[user.UUID]; exists {
				continue
			}
		}
		if old, exists := nextByID[user.ID]; exists && old.UUID != user.UUID {
			delete(nextUsers, old.UUID)
		}
		nextUsers[user.UUID], nextByID[user.ID] = user, user
	}
	return nextUsers, nextByID, usersFromMap(nextUsers)
}

func (e *Engine) updateUsers(tag string, users []core.User, mode userUpdateMode) error {
	part := PartitionUsers(users)
	e.mu.Lock()
	state := e.inbounds[tag]
	if state == nil {
		e.mu.Unlock()
		return fmt.Errorf("v6core: inbound %q not found", tag)
	}
	if state.stopping || e.stopping {
		e.mu.Unlock()
		return fmt.Errorf("v6core: inbound %q is stopping", tag)
	}
	e.mu.Unlock()
	state.reloadMu.Lock()
	reloadLocked := true
	defer func() {
		if reloadLocked {
			state.reloadMu.Unlock()
		}
	}()
	e.mu.Lock()
	if e.inbounds[tag] != state || state.stopping || e.stopping {
		e.mu.Unlock()
		return fmt.Errorf("v6core: inbound %q is stopping", tag)
	}
	nextUsers, nextByID, nextList := mergeUserUpdate(state.users, state.byID, part, mode)
	prevWorkers := state.workerDecision.Effective
	needDowngrade := prevWorkers > 1 && hasStrictDeviceLimit(nextList)
	e.mu.Unlock()
	if needDowngrade {
		e.logger.Warn("v6 inbound downgrading to single worker for device_limit", "tag", tag, "previous_workers", prevWorkers)
		// 按 applyMu -> reloadMu -> mu 锁序重建入站，先释放 reloadMu 防止锁序反转。
		reloadLocked = false
		state.reloadMu.Unlock()
		if err := e.downgradeForDeviceLimit(tag, users, mode); err != nil {
			return err
		}
		if len(part.Rejected) > 0 {
			return &UserLimitsRejectedError{Rejected: part.Rejected}
		}
		return nil
	}
	if err := e.reloadUsers(state, nextUsers, nextByID, nextList); err != nil {
		return err
	}
	if len(part.Rejected) > 0 {
		return &UserLimitsRejectedError{Rejected: part.Rejected}
	}
	return nil
}

func (e *Engine) downgradeForDeviceLimit(tag string, users []core.User, mode userUpdateMode) error {
	part := PartitionUsers(users)
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	e.mu.Lock()
	state := e.inbounds[tag]
	e.mu.Unlock()
	if state == nil {
		return fmt.Errorf("v6core: inbound %q not found", tag)
	}
	state.reloadMu.Lock()
	defer state.reloadMu.Unlock()
	e.mu.Lock()
	if e.inbounds[tag] != state || state.stopping || e.stopping {
		e.mu.Unlock()
		return fmt.Errorf("v6core: inbound %q is stopping", tag)
	}
	nextUsers, nextByID, nextList := mergeUserUpdate(state.users, state.byID, part, mode)
	if state.workerDecision.Effective <= 1 {
		e.mu.Unlock()
		return e.reloadUsers(state, nextUsers, nextByID, nextList)
	}
	cfg, routing := cloneInbound(state.cfg), state.routing
	e.mu.Unlock()
	return e.applyInboundWithUsersLocked(cfg, routing, nextList)
}

func (e *Engine) reloadUsers(state *inboundState, nextUsers map[string]core.User, nextByID map[int64]core.User, nextList []core.User) error {
	raw, renderedSecrets, err := RenderUsersFile(state.spec, nextList)
	if err != nil {
		return err
	}
	e.mu.Lock()
	if e.inbounds[state.tag] != state || state.stopping || e.stopping {
		e.mu.Unlock()
		return errors.New("v6core: inbound is stopping")
	}
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	oldRaw := append([]byte(nil), state.usersRaw...)
	oldUsers := usersFromMap(state.users)
	_, oldRenderedSecrets, _ := RenderUsersFile(state.spec, oldUsers)
	p := state.process
	drainReloadChan(state.reloadNotify)
	oldSecrets := e.secretsForInbound(state.spec, state.resolved, oldUsers, oldRenderedSecrets)
	newSecrets := e.secretsForInbound(state.spec, state.resolved, nextList, renderedSecrets)
	if p != nil && p.parser != nil {
		union := append(append([]string(nil), oldSecrets...), newSecrets...)
		p.parser.redactor.SetSecrets(union)
		p.redactor.SetSecrets(union)
	}
	valid := e.inbounds[state.tag] == state && !state.stopping && !e.stopping && (p == nil || (state.process == p && p.alive()))
	if valid {
		_, err = WriteSecretFileAtomic(state.dir, "users.tab", raw)
	}
	e.mu.Unlock()
	if !valid {
		return errors.New("v6core: inbound is stopping")
	}
	if err != nil {
		return err
	}
	commit := func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		if e.inbounds[state.tag] != state || state.stopping || e.stopping || (p != nil && state.process != p) {
			return false
		}
		state.users, state.byID, state.usersRaw = nextUsers, nextByID, raw
		if p != nil && p.parser != nil {
			p.parser.redactor.SetSecrets(newSecrets)
			p.redactor.SetSecrets(newSecrets)
		}
		return true
	}
	restore := func() {
		e.mu.Lock()
		if e.inbounds[state.tag] == state && state.process == p && p != nil && p.parser != nil {
			p.parser.redactor.SetSecrets(oldSecrets)
			p.redactor.SetSecrets(oldSecrets)
		}
		e.mu.Unlock()
	}
	if p == nil {
		if !commit() {
			return errors.New("v6core: inbound is stopping")
		}
		return nil
	}
	if err := p.signal(sigHUP); err != nil {
		_ = e.rollbackUsersFile(state, p, oldRaw)
		restore()
		return err
	}
	e.mu.Lock()
	expected := state.workerDecision.Effective
	e.mu.Unlock()
	if expected < 1 {
		expected = 1
	}
	okCount := 0
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for okCount < expected {
		select {
		case result := <-state.reloadNotify:
			if result.OK {
				okCount++
				continue
			}
			_ = e.rollbackUsersFile(state, p, oldRaw)
			if expected > 1 && okCount > 0 {
				_ = p.signal(sigHUP)
			}
			restore()
			return fmt.Errorf("v6 users reload rejected: %s", result.Reason)
		case <-p.done:
			return errors.New("v6 users reload interrupted: child exited")
		case <-ctx.Done():
			return errors.New("v6 users reload interrupted: engine stopped")
		case <-timer.C:
			_ = e.rollbackUsersFile(state, p, oldRaw)
			if expected > 1 && okCount > 0 {
				_ = p.signal(sigHUP)
			}
			restore()
			return errors.New("v6 users reload timed out")
		}
	}
	if !commit() {
		return errors.New("v6core: inbound is stopping")
	}
	return nil
}

func (e *Engine) rollbackUsersFile(state *inboundState, p *childProcess, oldRaw []byte) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.inbounds[state.tag] != state || state.stopping || e.stopping || state.process != p || p == nil || !p.alive() {
		return nil
	}
	_, err := WriteSecretFileAtomic(state.dir, "users.tab", oldRaw)
	return err
}

func (e *Engine) OnlineIPs(tag string) map[int64][]string {
	e.mu.Lock()
	state := e.inbounds[tag]
	if state == nil {
		e.mu.Unlock()
		return map[int64][]string{}
	}
	p := state.process
	before := state.onlineRecvSeq
	expected := state.workerDecision.Effective
	if expected < 1 {
		expected = 1
	}
	if expected > 1 && p != nil {
		state.onlineCollecting = true
		state.onlineCollectCount = 0
		state.onlineCollectMap = make(map[int64]map[string]struct{})
	}
	drainUintChan(state.onlineNotify)
	e.mu.Unlock()
	if p != nil && p.signal(sigURG) == nil {
		want := before + uint64(expected)
		timer := time.NewTimer(time.Second)
		for {
			select {
			case seq := <-state.onlineNotify:
				if seq >= want {
					timer.Stop()
					goto onlineDone
				}
			case <-timer.C:
				goto onlineDone
			}
		}
	}
onlineDone:
	e.mu.Lock()
	if expected > 1 && state.onlineCollecting {
		if state.onlineCollectCount > 0 && len(state.onlineBySource) == 0 {
			state.online = flattenOnlineMap(state.onlineCollectMap)
		}
		state.onlineCollecting = false
		state.onlineCollectCount = 0
		state.onlineCollectMap = nil
	}
	result := cloneOnline(state.online)
	e.mu.Unlock()
	return result
}

func (e *Engine) SetRouting(tag string, routing *core.Routing) error {
	if err := validateRouting(routing); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.inbounds[tag]
	if state == nil {
		return fmt.Errorf("v6core: inbound %q not found", tag)
	}
	state.routing = routing
	return nil
}

func (e *Engine) InboundReady(tag string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.inbounds[tag]
	if state == nil || !state.process.alive() || state.stopping || e.stopping {
		return fmt.Errorf("v6core: inbound %q is not running", tag)
	}
	return nil
}

func (e *Engine) SetInboundOwner(string, string, string) {}

func (e *Engine) InboundCertNotAfter(tag string) (time.Time, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.inbounds[tag]
	if state == nil || state.resolved == nil || state.resolved.NotAfter.IsZero() {
		return time.Time{}, false
	}
	return state.resolved.NotAfter, true
}

func (e *Engine) GroupHealth(string) []core.GroupMemberHealth { return nil }
