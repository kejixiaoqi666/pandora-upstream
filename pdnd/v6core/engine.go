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
	DisableDefenseFlags     bool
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
	defense      *v6DefenseManager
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

	lastSeen            map[uint64]seenTraffic
	ended               map[uint64]uint64
	pending             map[uint64]core.UserTraffic
	online              map[int64][]string
	trafficSeq          uint64
	onlineSeq           uint64
	trafficNotify       chan uint64
	onlineNotify        chan uint64
	trafficSourceNotify chan sourceNotify
	onlineSourceNotify  chan sourceNotify
	defenseNotify       chan sourceNotify
	reloadNotify        chan reloadResult
	defenseReloadNotify chan defenseReloadResult
	reloadMu            sync.Mutex
	// 锁序：trafficPollMu / onlinePollMu -> e.mu；绝不在 applyMu / reloadMu 内持有。
	trafficPollMu     sync.Mutex
	onlinePollMu      sync.Mutex
	starting             bool
	defenseAppliedSeq    uint64
	defenseSkipReplay    bool
	defenseBundleEnabled bool

	workerDecision       WorkerDecision
	lastSeenBySource     map[string]map[uint64]seenTraffic
	endedBySource        map[string]map[uint64]uint64
	anonSlots            map[uint64][]anonTrafficSlot
	trafficRecvSeq       uint64
	onlineRecvSeq        uint64
	defenseRecvSeq       uint64
	onlineBySource       map[string]map[int64]map[string]struct{}
	onlineRoundActive    bool
	onlineRoundBySource  map[string]map[int64]map[string]struct{}
	defenseStatsOffset   defenseStatsCounters
	defenseStatsBySource map[string]defenseStatsCounters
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
	return &Engine{
		opts:         opts,
		logger:       opts.Logger,
		root:         filepath.Join(opts.StateDir, "v6core-run"),
		inbounds:     make(map[string]*inboundState),
		carryPending: make(map[string]map[uint64]core.UserTraffic),
		defense:      newV6DefenseManager(),
	}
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
	// 先加锁并确认未启动，避免重复 Start() 误清运行中入站目录（PDND-08）。
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return nil
	}
	e.mu.Unlock()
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
	if e.inbounds[tag] != state || state.stopping || state.starting || e.stopping {
		e.mu.Unlock()
		return fmt.Errorf("v6core: inbound %q is stopping or starting", tag)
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
	if e.inbounds[tag] != state || state.stopping || state.starting || e.stopping {
		e.mu.Unlock()
		return fmt.Errorf("v6core: inbound %q is stopping or starting", tag)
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
	if e.inbounds[tag] != state || state.stopping || state.starting || e.stopping {
		e.mu.Unlock()
		return fmt.Errorf("v6core: inbound %q is stopping or starting", tag)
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
	if e.inbounds[state.tag] != state || state.stopping || state.starting || e.stopping {
		e.mu.Unlock()
		return errors.New("v6core: inbound is stopping or starting")
	}
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	expected := state.workerDecision.Effective
	if expected < 1 {
		expected = 1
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
	valid := e.inbounds[state.tag] == state && !state.stopping && !state.starting && !e.stopping && (p == nil || (state.process == p && p.alive()))
	if valid {
		_, err = WriteSecretFileAtomic(state.dir, "users.tab", raw)
	}
	e.mu.Unlock()
	if !valid {
		return errors.New("v6core: inbound is stopping or starting")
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
		e.forceRollbackRestartUsers(state, p, oldRaw)
		return err
	}
	seenOK := make(map[string]struct{}, expected)
	anonOK := 0
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for len(seenOK)+anonOK < expected {
		select {
		case result := <-state.reloadNotify:
			if result.OK {
				if result.SourceID != "" {
					seenOK[result.SourceID] = struct{}{}
				} else if expected == 1 {
					anonOK++
				}
				// 多核（expected > 1）严禁把空 SourceID 计入成功数。
				continue
			}
			// 仅单核明确收到唯一拒绝回执（无在途行）时走二次 SIGHUP 回滚确认；
			// 多核遇拒绝直接回写 oldRaw 并强制重启子进程，杜绝迟到 ACK 伪造回滚确认。
			if expected == 1 {
				e.rollbackAndConfirmUsers(state, p, oldRaw, restore, 1)
			} else {
				e.forceRollbackRestartUsers(state, p, oldRaw)
			}
			return fmt.Errorf("v6 users reload rejected: %s", result.Reason)
		case <-p.done:
			// 子进程已退出：若入站/引擎未在停止中，仍回写 oldRaw 防止重启读到未提交名单，且不提前收窄脱敏。
			if err := e.rollbackUsersFileIfActive(state, p, oldRaw); err != nil {
				e.warnLog("v6 users rollback write failed after child exit", "tag", state.tag, "err", sanitizeFileErr(err))
			}
			return errors.New("v6 users reload interrupted: child exited")
		case <-ctx.Done():
			if err := e.rollbackUsersFileIfActive(state, p, oldRaw); err != nil {
				e.warnLog("v6 users rollback write failed after engine stop", "tag", state.tag, "err", sanitizeFileErr(err))
			}
			return errors.New("v6 users reload interrupted: engine stopped")
		case <-timer.C:
			e.forceRollbackRestartUsers(state, p, oldRaw)
			return errors.New("v6 users reload timed out")
		}
	}
	if !commit() {
		return errors.New("v6core: inbound is stopping")
	}
	return nil
}

// forceRollbackRestartUsers 在超时、多核拒绝或信号失败时回写 oldRaw，保持并集脱敏直到旧子进程 stderr 排空，
// 并强制停止旧子进程交由 watchInbound 按已提交的 oldRaw 重建一致状态。
func (e *Engine) forceRollbackRestartUsers(state *inboundState, p *childProcess, oldRaw []byte) {
	if err := e.rollbackUsersFileIfActive(state, p, oldRaw); err != nil {
		e.warnLog("v6 users rollback write failed, stopping child", "tag", state.tag, "err", sanitizeFileErr(err))
	}
	if p != nil {
		_ = p.stop(5 * time.Second)
	}
}

// rollbackAndConfirmUsers 仅在单核明确收到唯一拒绝回执后写回旧用户名单并补发回滚 SIGHUP；
// 多核或回滚失败/超时一律转走 forceRollbackRestartUsers 保持并集脱敏并强制重启。
func (e *Engine) rollbackAndConfirmUsers(state *inboundState, p *childProcess, oldRaw []byte, restore func(), expected int) {
	if expected < 1 {
		expected = 1
	}
	if expected > 1 {
		e.forceRollbackRestartUsers(state, p, oldRaw)
		return
	}
	drainReloadChan(state.reloadNotify)
	if err := e.rollbackUsersFileIfActive(state, p, oldRaw); err != nil {
		e.warnLog("v6 users rollback write failed, restarting child", "tag", state.tag, "err", sanitizeFileErr(err))
		if p != nil {
			_ = p.stop(5 * time.Second)
		}
		return
	}
	e.mu.Lock()
	active := e.inbounds[state.tag] == state && !state.stopping && !e.stopping && state.process == p
	e.mu.Unlock()
	if !active || p == nil || !p.alive() {
		return
	}
	if err := p.signal(sigHUP); err != nil {
		e.warnLog("v6 users rollback signal failed, restarting child", "tag", state.tag, "err", err)
		_ = p.stop(5 * time.Second)
		return
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case res := <-state.reloadNotify:
		if !res.OK {
			e.warnLog("v6 users rollback rejected, restarting child", "tag", state.tag, "reason", res.Reason)
			_ = p.stop(5 * time.Second)
			return
		}
		restore()
	case <-p.done:
		return
	case <-timer.C:
		e.warnLog("v6 users rollback timed out, restarting child", "tag", state.tag)
		_ = p.stop(5 * time.Second)
		return
	}
}

func (e *Engine) rollbackUsersFileIfActive(state *inboundState, p *childProcess, oldRaw []byte) error {
	_ = p
	e.mu.Lock()
	defer e.mu.Unlock()
	// 仅检查入站仍归属活跃且未进入停止中，防止 watchInbound 先置 state.process=nil 漏回写 oldRaw。
	if e.inbounds[state.tag] != state || state.stopping || e.stopping {
		return nil
	}
	if _, err := os.Stat(state.dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		e.warnLog("v6 users rollback stat dir failed", "tag", state.tag, "err", sanitizeFileErr(err))
		return err
	}
	_, err := WriteSecretFileAtomic(state.dir, "users.tab", oldRaw)
	if err != nil {
		e.warnLog("v6 users rollback write failed", "tag", state.tag, "err", sanitizeFileErr(err))
	}
	return err
}

func (e *Engine) OnlineIPs(tag string) map[int64][]string {
	e.mu.Lock()
	state := e.inbounds[tag]
	e.mu.Unlock()
	if state == nil {
		return map[int64][]string{}
	}
	state.onlinePollMu.Lock()
	defer state.onlinePollMu.Unlock()

	e.mu.Lock()
	if e.inbounds[tag] != state || state.stopping || e.stopping {
		result := cloneOnline(state.online)
		e.mu.Unlock()
		return result
	}
	p := state.process
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	expected := state.workerDecision.Effective
	if expected < 1 {
		expected = 1
	}
	if expected > 1 && p != nil {
		state.onlineRoundActive = true
		state.onlineRoundBySource = make(map[string]map[int64]map[string]struct{})
	}
	if state.onlineSourceNotify == nil {
		state.onlineSourceNotify = make(chan sourceNotify, notifyChanCap(expected))
	}
	drainSourceChan(state.onlineSourceNotify)
	notifyCh := state.onlineSourceNotify
	e.mu.Unlock()
	signaled := false
	if p != nil && p.signal(sigURG) == nil {
		signaled = true
		if got := waitSourceACKs(ctx, notifyCh, expected, time.Second); got < expected {
			e.warnLog("v6 online snapshot poll incomplete", "tag", tag, "got", got, "want", expected, "missing", expected-got)
		}
	}
	e.mu.Lock()
	if expected > 1 && state.onlineRoundActive {
		if signaled {
			// 仅用本轮唯一来源集合覆盖，防止上一轮超时未回复的 worker 残留过期在线设备。
			state.onlineBySource = state.onlineRoundBySource
			state.online = flattenOnlineMap(unionOnlineBySource(state.onlineBySource))
		}
		state.onlineRoundActive = false
		state.onlineRoundBySource = nil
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
