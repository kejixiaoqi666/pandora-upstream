package v6core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

const (
	sigHUP    = syscall.Signal(1)
	sigTERM   = syscall.Signal(15)
	sigURG    = syscall.Signal(23)
	sigWINCH  = syscall.Signal(28)
	readyWait = 5 * time.Second
)

type processSpec struct {
	BinPath            string
	Args               []string
	UsersPath          string
	ListenIP           string
	Port               int
	Network            string
	TrafficIntervalSec int
	Workers            int
	ParentDeathFD      bool
	ParentDeathFDSet   bool
	Logger             *slog.Logger
	Redactor           Redactor
	Epoch              uint64
	OnTraffic          func(trafficSnapshot)
	OnOnline           func(onlineSnapshot)
	OnReload           func(reloadResult)
	OnDefense          func(defenseSnapshot)
	OnDefenseReload    func(defenseReloadResult)
}

// sourceNotify 携带帧序号与唯一来源标识（worker/pid），用于按唯一 worker 收齐快照。
type sourceNotify struct {
	seq      uint64
	sourceID string
}

type childProcess struct {
	cmd      *exec.Cmd
	parser   *stderrParser
	parentW  *os.File
	done     chan struct{}
	exitMu   sync.Mutex
	exitErr  error
	logger   *slog.Logger
	redactor Redactor
}

func (p *childProcess) alive() bool {
	if p == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

func startChild(ctx context.Context, spec processSpec) (*childProcess, error) {
	if spec.Logger == nil {
		spec.Logger = slog.Default()
	}
	if spec.Redactor == nil {
		spec.Redactor = noopRedactor{}
	}
	args := append([]string(nil), spec.Args...)
	if spec.UsersPath != "" {
		args = append(args, "--users-file", spec.UsersPath, "--allow-empty-users")
	}
	if spec.TrafficIntervalSec <= 0 {
		spec.TrafficIntervalSec = 1
	}
	args = append(args, "--traffic-report-interval-s", strconv.Itoa(spec.TrafficIntervalSec))
	parentDeath := spec.ParentDeathFD
	if !spec.ParentDeathFDSet && !parentDeath {
		// The explicit false value is reserved for compatibility tests. New
		// engine instances set this field true by default.
		parentDeath = runtime.GOOS != "windows"
	}
	var parentR, parentW *os.File
	var err error
	if parentDeath && runtime.GOOS != "windows" {
		parentR, parentW, err = os.Pipe()
		if err != nil {
			return nil, fmt.Errorf("create parent-death pipe: %w", err)
		}
		args = append(args, "--parent-death-fd", "3")
	}
	cmd := exec.Command(spec.BinPath, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	configureSysProcAttr(cmd.SysProcAttr)
	if parentR != nil {
		cmd.ExtraFiles = []*os.File{parentR}
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		closeFiles(parentR, parentW)
		return nil, fmt.Errorf("capture v6 stderr: %w", err)
	}
	cmd.Stderr = stderrW
	p := &childProcess{
		cmd: cmd, parentW: parentW, done: make(chan struct{}), logger: spec.Logger, redactor: spec.Redactor,
	}
	if spec.Workers > 1 {
		p.parser = newStderrParserWithWorkers(spec.Epoch, spec.Redactor, spec.Logger, spec.OnTraffic, spec.OnOnline, spec.OnReload, true)
	} else {
		p.parser = newStderrParser(spec.Epoch, spec.Redactor, spec.Logger, spec.OnTraffic, spec.OnOnline, spec.OnReload)
	}
	p.parser.onDefense = spec.OnDefense
	p.parser.onDefenseReload = spec.OnDefenseReload
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			closeFiles(parentR, parentW, stderrR, stderrW)
			started <- err
			return
		}
		if parentR != nil {
			_ = parentR.Close()
		}
		_ = stderrW.Close()
		p.parser.start(stderrR)
		started <- nil
		err := cmd.Wait()
		if parentW != nil {
			_ = parentW.Close()
		}
		p.exitMu.Lock()
		p.exitErr = err
		p.exitMu.Unlock()
		close(p.done)
	}()
	select {
	case err := <-started:
		if err != nil {
			return nil, fmt.Errorf("start v6 child: %w", err)
		}
	case <-ctx.Done():
		if err := <-started; err == nil {
			_ = p.stop(time.Second)
		}
		return nil, ctx.Err()
	}
	return p, nil
}

func closeFiles(files ...*os.File) {
	for _, file := range files {
		if file != nil {
			_ = file.Close()
		}
	}
}

func (p *childProcess) signal(sig syscall.Signal) error {
	if p == nil || p.cmd == nil || p.cmd.Process == nil {
		return os.ErrProcessDone
	}
	return p.cmd.Process.Signal(sig)
}

func (p *childProcess) waitParserDone(timeout time.Duration) {
	if p == nil || p.parser == nil {
		return
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	// 先等待读协程收完管道 EOF，超时再强杀子进程树强制关闭管道，避免截断已入队尾帧。
	if p.parser.readDone != nil {
		timer := time.NewTimer(timeout)
		select {
		case <-p.parser.readDone:
			timer.Stop()
		case <-timer.C:
			if runtime.GOOS != "windows" && p.cmd != nil && p.cmd.Process != nil && p.cmd.Process.Pid > 0 {
				killProcessTree(p.cmd.Process.Pid)
			}
			if p.logger != nil {
				p.logger.Warn("timed out waiting for v6 stderr pipe EOF", "timeout", timeout)
			}
		}
	}
	// 再额外等待消费协程把已入队 structCh 的尾帧全部处理入账。
	const drainExtra = 5 * time.Second
	drainTimer := time.NewTimer(drainExtra)
	defer drainTimer.Stop()
	select {
	case <-p.parser.done:
	case <-drainTimer.C:
		if p.logger != nil {
			p.logger.Warn("timed out waiting for v6 stderr parser drain", "timeout", drainExtra)
		}
	}
}

func (p *childProcess) stop(grace time.Duration) error {
	if p == nil {
		return nil
	}
	select {
	case <-p.done:
		p.waitParserDone(3 * time.Second)
		return nil
	default:
	}
	_ = p.signal(sigTERM)
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-p.done:
		p.waitParserDone(3 * time.Second)
		return p.error()
	case <-timer.C:
		if p.cmd != nil && p.cmd.Process != nil {
			if runtime.GOOS == "windows" {
				_ = p.cmd.Process.Kill()
			} else {
				killProcessTree(p.cmd.Process.Pid)
			}
		}
		<-p.done
		p.waitParserDone(3 * time.Second)
		return p.error()
	}
}

func (p *childProcess) error() error {
	p.exitMu.Lock()
	defer p.exitMu.Unlock()
	return p.exitErr
}

func (p *childProcess) ready(ctx context.Context, network, listenIP string, port int) error {
	if port <= 0 {
		return nil
	}
	deadline := time.NewTimer(readyWait)
	defer deadline.Stop()
	for {
		select {
		case <-deadline.C:
			return fmt.Errorf("v6 child readiness timeout on %s:%d", listenIP, port)
		case <-ctx.Done():
			return ctx.Err()
		case <-p.done:
			return fmt.Errorf("v6 child exited before readiness: %s", redactError(p.redactor, p.error()))
		default:
		}
		if strings.EqualFold(network, "tcp") || network == "" {
			host := listenIP
			if host == "" || host == "0.0.0.0" {
				host = "127.0.0.1"
			}
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 100*time.Millisecond)
			if err == nil {
				_ = conn.Close()
				return nil
			}
		} else {
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-p.done:
				timer.Stop()
				return fmt.Errorf("v6 child exited before UDP readiness: %s", redactError(p.redactor, p.error()))
			case <-timer.C:
				return nil
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func redactError(redactor Redactor, err error) string {
	if err == nil {
		return ""
	}
	msg := sanitizeFileErr(err)
	if redactor == nil {
		return msg
	}
	return redactor.Redact(msg)
}

func notifyUint(ch chan uint64, value uint64) {
	if ch == nil {
		return
	}
	select {
	case ch <- value:
	default:
	}
}

func notifySource(ch chan sourceNotify, seq uint64, sourceID string) {
	if ch == nil {
		return
	}
	select {
	case ch <- sourceNotify{seq: seq, sourceID: sourceID}:
	default:
	}
}

func drainSourceChan(ch chan sourceNotify) {
	if ch == nil {
		return
	}
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func notifyChanCap(effective int) int {
	c := effective * 4
	if c < 16 {
		return 16
	}
	return c
}

func takePending(state *inboundState) []core.UserTraffic {
	result := make([]core.UserTraffic, 0, len(state.pending))
	for _, traffic := range state.pending {
		result = append(result, traffic)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].ID != result[j].ID {
			return result[i].ID < result[j].ID
		}
		return result[i].ChainCode < result[j].ChainCode
	})
	state.pending = make(map[uint64]core.UserTraffic)
	return result
}

func usersFromMap(users map[string]core.User) []core.User {
	result := make([]core.User, 0, len(users))
	for _, user := range users {
		result = append(result, user)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].ID != result[j].ID {
			return result[i].ID < result[j].ID
		}
		return result[i].UUID < result[j].UUID
	})
	return result
}

func cloneUsers(source map[string]core.User) map[string]core.User {
	result := make(map[string]core.User, len(source))
	for uuid, user := range source {
		result[uuid] = user
	}
	return result
}

func cloneUsersByID(source map[int64]core.User) map[int64]core.User {
	result := make(map[int64]core.User, len(source))
	for id, user := range source {
		result[id] = user
	}
	return result
}

func cloneOnline(source map[int64][]string) map[int64][]string {
	result := make(map[int64][]string, len(source))
	for uid, devices := range source {
		result[uid] = append([]string(nil), devices...)
	}
	return result
}

func cfgTag(cfg *core.InboundConfig) string {
	if cfg == nil {
		return ""
	}
	return cfg.Tag
}

func cloneInbound(cfg *core.InboundConfig) *core.InboundConfig {
	if cfg == nil {
		return nil
	}
	copy := *cfg
	return &copy
}

func sanitizeTag(tag string) string {
	hash := sha256.Sum256([]byte(tag))
	return hex.EncodeToString(hash[:16])
}

func validateRouting(routing *core.Routing) error {
	if routing == nil {
		return nil
	}
	if len(routing.Outbounds) > 0 || len(routing.Routes) > 0 || len(routing.RuleSets) > 0 || (routing.Final != "" && routing.Final != "direct") {
		return errors.New("v6core: routing and non-direct outbound are unsupported")
	}
	return nil
}

func redactWrapped(redactor Redactor, err error) error {
	if err == nil {
		return nil
	}
	return errors.New(redactError(redactor, err))
}

func (e *Engine) ensureStarted() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.started || e.stopping {
		return errors.New("v6core: engine is not started")
	}
	return nil
}

func (e *Engine) applyConfigError(tag string, err error) error {
	if err == nil {
		return nil
	}
	previous := false
	e.mu.Lock()
	if tag != "" {
		if state := e.inbounds[tag]; state != nil && state.process.alive() && !state.stopping && !e.stopping {
			previous = true
		}
	}
	e.mu.Unlock()
	if !previous {
		return err
	}
	return &core.ConfigApplyError{Err: err, PreviousPreserved: true}
}

func (e *Engine) resolveCert(dir string, cert CertSpec) (*ResolvedCert, error) {
	if cert.Mode == "" && len(cert.CertPEM) == 0 && cert.CertPath == "" && cert.Identifier == "" {
		return nil, nil
	}
	return ResolveInboundCert(dir, cert, e.certResolver())
}

func materializeCertFiles(dir string, resolved *ResolvedCert) (*ResolvedCert, error) {
	if resolved == nil {
		return nil, nil
	}
	certPEM, err := os.ReadFile(resolved.CertPath)
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(resolved.KeyPath)
	if err != nil {
		return nil, err
	}
	certPath, err := WriteSecretFileAtomic(dir, "cert.pem", certPEM)
	if err != nil {
		return nil, err
	}
	keyPath, err := WriteSecretFileAtomic(dir, "key.pem", keyPEM)
	if err != nil {
		return nil, err
	}
	copy := *resolved
	copy.CertPath, copy.KeyPath = certPath, keyPath
	copy.KeyPEM = append([]byte(nil), keyPEM...)
	return &copy, nil
}

func (e *Engine) secretsForInbound(spec *TranslatedInbound, resolved *ResolvedCert, users []core.User, renderedSecrets []string) []string {
	capacity := len(users) + len(renderedSecrets) + 4
	if spec != nil {
		capacity += len(spec.ExtraSecrets) + len(spec.SecretFiles)
	}
	secrets := make([]string, 0, capacity)
	for _, user := range users {
		secrets = append(secrets, user.UUID)
	}
	secrets = append(secrets, renderedSecrets...)
	if spec != nil {
		for _, secret := range spec.ExtraSecrets {
			secrets = append(secrets, strings.TrimSpace(secret))
		}
		for _, file := range spec.SecretFiles {
			secrets = append(secrets, strings.TrimSpace(string(file.Content)))
		}
		secrets = appendPEMSecrets(secrets, spec.Cert.KeyPEM)
	}
	if resolved != nil {
		secrets = appendPEMSecrets(secrets, resolved.KeyPEM)
	}
	return secrets
}
func appendPEMSecrets(secrets []string, data []byte) []string {
	value := strings.TrimSpace(string(data))
	if value == "" {
		return secrets
	}
	secrets = append(secrets, value)
	for _, line := range strings.Split(value, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "-----") {
			secrets = append(secrets, line)
		}
	}
	return secrets
}
func (e *Engine) redactorForInbound(spec *TranslatedInbound, resolved *ResolvedCert, users []core.User) Redactor {
	r := NewRedactor()
	var rendered []string
	if spec != nil {
		_, rendered, _ = RenderUsersFile(spec, users)
	}
	r.SetSecrets(e.secretsForInbound(spec, resolved, users, rendered))
	return r
}
