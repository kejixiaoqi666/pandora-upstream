package v6core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

func (e *Engine) certificateMonitor(ctx context.Context, certStop <-chan struct{}, certDone chan struct{}) {
	defer close(certDone)
	ticker := time.NewTicker(certificateMonitorInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			e.mu.Lock()
			states := make([]*inboundState, 0, len(e.inbounds))
			for _, state := range e.inbounds {
				if state.resolved != nil && state.spec != nil && (state.spec.Cert.Mode == core.CertModeFile || state.spec.Cert.Mode == core.CertModeACME) {
					states = append(states, state)
				}
			}
			e.mu.Unlock()
			for _, state := range states {
				e.mu.Lock()
				if e.inbounds[state.tag] != state || state.resolved == nil || state.spec == nil || state.stopping || e.stopping {
					e.mu.Unlock()
					continue
				}
				path, keyPath, expectedDigest := state.certSource, state.spec.Cert.KeyPath, state.resolved.Digest
				mode, identifier := state.spec.Cert.Mode, state.spec.Cert.Identifier
				if path == "" {
					path = state.resolved.CertPath
				}
				if keyPath == "" {
					keyPath = state.resolved.KeyPath
				}
				e.mu.Unlock()
				var currentDigest string
				if mode == core.CertModeACME {
					resolver := e.certResolver()
					if resolver == nil {
						continue
					}
					pair, ok := resolver.Certificate(identifier)
					if !ok || pair == nil {
						continue
					}
					certPEM, keyPEM, err := encodeCertificate(pair)
					if err != nil {
						continue
					}
					currentDigest = certDigest(certPEM, keyPEM)
				} else {
					data, err := os.ReadFile(path)
					if err != nil {
						continue
					}
					keyData, err := os.ReadFile(keyPath)
					if err != nil {
						continue
					}
					currentDigest = certDigest(data, keyData)
				}
				if currentDigest == expectedDigest {
					continue
				}
				if err := e.refreshInboundCert(state, currentDigest); err != nil {
					e.mu.Lock()
					current := e.inbounds[state.tag] == state
					users := usersFromMap(state.users)
					e.mu.Unlock()
					if current {
						e.logger.Warn("v6 certificate refresh failed", "tag", state.tag, "err", redactError(e.redactorForInbound(state.spec, state.resolved, users), err))
					}
				}
			}
		case <-certStop:
			return
		case <-ctx.Done():
			return
		}
	}
}

func (e *Engine) refreshInboundCert(state *inboundState, digest string) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	state.reloadMu.Lock()
	defer state.reloadMu.Unlock()
	e.mu.Lock()
	if e.inbounds[state.tag] != state || state.stopping || e.stopping || state.resolved == nil || state.resolved.Digest == digest {
		e.mu.Unlock()
		return nil
	}
	users := usersFromMap(state.users)
	cfg, routing := cloneInbound(state.cfg), state.routing
	e.mu.Unlock()
	return e.applyInboundWithUsersLocked(cfg, routing, users)
}
func (e *Engine) ApplyInbound(cfg *core.InboundConfig, routing *core.Routing) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	e.mu.Lock()
	var old *inboundState
	if cfg != nil {
		old = e.inbounds[cfgTag(cfg)]
	}
	e.mu.Unlock()
	if old != nil {
		old.reloadMu.Lock()
		defer old.reloadMu.Unlock()
	}
	e.mu.Lock()
	var users []core.User
	if old != nil && e.inbounds[old.tag] == old {
		users = usersFromMap(old.users)
	}
	e.mu.Unlock()
	return e.applyInboundWithUsersLocked(cfg, routing, users)
}
func (e *Engine) ApplyInboundWithUsers(cfg *core.InboundConfig, routing *core.Routing, users []core.User) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	if cfg != nil {
		e.mu.Lock()
		state := e.inbounds[cfg.Tag]
		e.mu.Unlock()
		if state != nil {
			state.reloadMu.Lock()
			defer state.reloadMu.Unlock()
		}
	}
	return e.applyInboundWithUsersLocked(cfg, routing, users)
}

func (e *Engine) applyInboundWithUsersLocked(cfg *core.InboundConfig, routing *core.Routing, users []core.User) error {
	if cfg == nil {
		return errors.New("v6core: nil inbound configuration")
	}
	tag := cfg.Tag
	if err := e.ensureStarted(); err != nil {
		return err
	}
	translated, err := TranslateInbound(cfg, routing)
	if err != nil {
		return e.applyConfigError(tag, err)
	}
	if err := validateRouting(routing); err != nil {
		return e.applyConfigError(tag, err)
	}
	part := PartitionUsers(users)
	if _, _, err := RenderUsersFile(translated, part.Accepted); err != nil {
		return e.applyConfigError(tag, err)
	}
	probeDir, err := os.MkdirTemp(e.root, ".preflight-")
	if err != nil {
		return e.applyConfigError(tag, err)
	}
	_, resolveErr := e.resolveCert(probeDir, translated.Cert)
	_ = os.RemoveAll(probeDir)
	if resolveErr != nil {
		return e.applyConfigError(tag, resolveErr)
	}
	e.mu.Lock()
	ctx := e.ctx
	e.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	resolvedFallback, fbErr := e.resolveRealityFallback(ctx, translated.RealityDest)
	if fbErr != nil {
		return e.applyConfigError(tag, fbErr)
	}

	e.mu.Lock()
	old := e.inbounds[tag]
	if old != nil {
		old.stopping = true
	}
	e.mu.Unlock()
	if old != nil {
		if err := e.stopInbound(old); err != nil {
			e.mu.Lock()
			oldUsers := usersFromMap(old.users)
			oldSpec, oldResolved := old.spec, old.resolved
			e.mu.Unlock()
			e.logger.Warn("v6 old inbound stop failed", "tag", tag, "err", redactError(e.redactorForInbound(oldSpec, oldResolved, oldUsers), err))
		}
		e.mu.Lock()
		if e.inbounds[tag] == old {
			delete(e.inbounds, tag)
		}
		mergePendingMap(e.ensureCarryLocked(tag), old.pending)
		old.pending = make(map[uint64]core.UserTraffic)
		e.mu.Unlock()
		_ = os.RemoveAll(old.dir)
	}

	e.mu.Lock()
	e.nextInst++
	instID := e.nextInst
	e.mu.Unlock()
	dir := filepath.Join(e.root, fmt.Sprintf("%s-%d", sanitizeTag(tag), instID))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create v6 inbound directory: %w", err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return err
	}
	usersRaw, _, err := RenderUsersFile(translated, part.Accepted)
	if err != nil {
		return fmt.Errorf("render users: %w", err)
	}
	usersPath, err := WriteSecretFileAtomic(dir, "users.tab", usersRaw)
	if err != nil {
		return fmt.Errorf("write users: %w", err)
	}
	resolved, err := e.resolveCert(dir, translated.Cert)
	if err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	if resolved, err = materializeCertFiles(dir, resolved); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	if _, err := PrepareSecretFiles(dir, translated.SecretFiles); err != nil {
		_ = os.RemoveAll(dir)
		return fmt.Errorf("write v6 secret files: %w", err)
	}

	e.mu.Lock()
	state := &inboundState{tag: tag, cfg: cloneInbound(cfg), routing: routing, spec: translated, dir: dir, users: make(map[string]core.User), byID: make(map[int64]core.User), usersRaw: usersRaw, resolved: resolved, certSource: translated.Cert.CertPath, realityFallback: resolvedFallback, epoch: 1, lastSeen: make(map[uint64]seenTraffic), ended: make(map[uint64]uint64), lastSeenBySource: make(map[string]map[uint64]seenTraffic), endedBySource: make(map[string]map[uint64]uint64), anonSlots: make(map[uint64][]anonTrafficSlot), pending: make(map[uint64]core.UserTraffic), online: make(map[int64][]string), trafficNotify: make(chan uint64, 8), onlineNotify: make(chan uint64, 8), reloadNotify: make(chan reloadResult, 8)}
	for _, user := range part.Accepted {
		state.users[user.UUID] = user
		state.byID[user.ID] = user
	}
	e.inbounds[tag] = state
	e.mu.Unlock()
	if err := e.startInbound(state, usersPath); err != nil {
		e.mu.Lock()
		delete(e.inbounds, tag)
		e.mu.Unlock()
		_ = os.RemoveAll(dir)
		return err
	}
	e.mu.Lock()
	mergePendingMap(state.pending, e.carryPending[tag])
	delete(e.carryPending, tag)
	e.mu.Unlock()
	go e.watchInbound(state)
	if len(part.Rejected) > 0 {
		return &UserLimitsRejectedError{Rejected: part.Rejected, Preload: true}
	}
	return nil
}

func (e *Engine) decideInboundWorkers(spec *TranslatedInbound, users []core.User) WorkerDecision {
	numCPU := 1
	if e.opts.NumCPU != nil {
		numCPU = e.opts.NumCPU()
	}
	cfg := e.workersCfg
	if cfg.Mode == "" {
		if parsed, err := ParseWorkersSpec(e.opts.Workers); err == nil {
			parsed.PinWorkers = e.opts.PinWorkers
			parsed.PinWorkersSet = e.opts.PinWorkersSet
			cfg = parsed
		}
	}
	return decideWorkers(spec, users, cfg, numCPU)
}

func (e *Engine) startInbound(state *inboundState, usersPath string) error {
	e.mu.Lock()
	if state.epoch == 0 {
		state.epoch = 1
	}
	epoch := state.epoch
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	tag, spec, resolved, dir, realityFallback := state.tag, *state.spec, state.resolved, state.dir, state.realityFallback
	users := usersFromMap(state.users)
	e.mu.Unlock()
	decision := e.decideInboundWorkers(&spec, users)
	wantCap := decision.Effective * 2
	if wantCap < 8 {
		wantCap = 8
	}
	e.mu.Lock()
	state.workerDecision = decision
	if cap(state.reloadNotify) < wantCap {
		state.reloadNotify = make(chan reloadResult, wantCap)
	}
	if cap(state.trafficNotify) < wantCap {
		state.trafficNotify = make(chan uint64, wantCap)
	}
	if cap(state.onlineNotify) < wantCap {
		state.onlineNotify = make(chan uint64, wantCap)
	}
	e.mu.Unlock()
	if decision.Effective > 1 {
		e.logger.Info("v6 inbound multicore enabled",
			"tag", tag,
			"protocol", spec.Protocol,
			"requested_workers", decision.Requested,
			"effective_workers", decision.Effective,
			"pin_workers", decision.PinWorkers,
			"num_cpu", decision.NumCPU,
			"note", decision.MultiWorkerNote,
		)
	} else {
		e.logger.Info("v6 inbound single worker",
			"tag", tag,
			"protocol", spec.Protocol,
			"requested_workers", decision.Requested,
			"effective_workers", 1,
			"num_cpu", decision.NumCPU,
			"reason", decision.FallbackReason,
		)
	}
	_, renderedSecrets, renderErr := RenderUsersFile(&spec, users)
	if renderErr != nil {
		return renderErr
	}
	redactor := NewRedactor()
	redactor.SetSecrets(e.secretsForInbound(&spec, resolved, users, renderedSecrets))
	args := append([]string(nil), spec.Args...)
	if realityFallback != "" {
		args = replaceArgValue(args, "--reality-fallback", realityFallback)
	}
	if resolved != nil && spec.NeedsTLS {
		args = append(args, "--tls13-cert", resolved.CertPath, "--tls13-key", resolved.KeyPath)
	}
	for _, secret := range spec.SecretFiles {
		args = append(args, secret.Flag, filepath.Join(dir, secret.Name))
	}
	args = appendWorkerArgs(args, decision)
	child, err := startChild(ctx, processSpec{BinPath: e.opts.BinPath, Args: args, UsersPath: usersPath, ListenIP: spec.ListenIP, Port: spec.Port, Network: spec.Network, TrafficIntervalSec: e.opts.TrafficFlushIntervalSec, Workers: decision.Effective, ParentDeathFD: e.opts.ParentDeathFD, ParentDeathFDSet: e.opts.ParentDeathFDSet, Logger: e.logger.With("v6_tag", tag), Redactor: redactor, Epoch: epoch, OnTraffic: func(snapshot trafficSnapshot) { e.commitTraffic(tag, epoch, snapshot) }, OnOnline: func(snapshot onlineSnapshot) { e.commitOnline(tag, epoch, snapshot) }, OnReload: func(result reloadResult) { e.commitReload(tag, epoch, result) }})
	if err != nil {
		return redactWrapped(redactor, err)
	}
	if err := child.ready(ctx, spec.Network, spec.ListenIP, spec.Port); err != nil {
		_ = child.stop(time.Second)
		return redactWrapped(redactor, err)
	}
	e.mu.Lock()
	if state.stopping || e.stopping || e.inbounds[tag] != state {
		e.mu.Unlock()
		_ = child.stop(time.Second)
		return errors.New("v6core: inbound stopped during startup")
	}
	state.process = child
	e.mu.Unlock()
	return nil
}
func (e *Engine) watchInbound(state *inboundState) {
	for {
		e.mu.Lock()
		p := state.process
		ctx := e.ctx
		stopping := state.stopping || e.stopping
		e.mu.Unlock()
		if p == nil || stopping || ctx == nil {
			return
		}
		<-p.done
		<-p.parser.done
		e.mu.Lock()
		if state.process != p || state.stopping || e.stopping {
			e.mu.Unlock()
			return
		}
		state.process = nil
		state.epoch++
		state.lastSeen = make(map[uint64]seenTraffic)
		state.ended = make(map[uint64]uint64)
		state.lastSeenBySource = make(map[string]map[uint64]seenTraffic)
		state.endedBySource = make(map[string]map[uint64]uint64)
		state.anonSlots = make(map[uint64][]anonTrafficSlot)
		state.trafficSeq = 0
		state.onlineSeq = 0
		state.trafficRecvSeq = 0
		state.onlineRecvSeq = 0
		state.onlineCollecting = false
		state.onlineCollectCount = 0
		state.onlineCollectMap = nil
		state.onlineBySource = nil
		epoch := state.epoch
		e.mu.Unlock()
		backoff := 500 * time.Millisecond
	restart:
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			state.reloadMu.Lock()
			e.mu.Lock()
			if state.stopping || e.stopping || e.inbounds[state.tag] != state {
				e.mu.Unlock()
				state.reloadMu.Unlock()
				return
			}
			state.epoch = epoch
			raw := append([]byte(nil), state.usersRaw...)
			dir := state.dir
			usersPath, writeErr := WriteSecretFileAtomic(dir, "users.tab", raw)
			e.mu.Unlock()
			if writeErr == nil {
				writeErr = e.startInbound(state, usersPath)
			}
			state.reloadMu.Unlock()
			if writeErr == nil {
				break restart
			} else {
				e.mu.Lock()
				users := usersFromMap(state.users)
				e.mu.Unlock()
				e.logger.Warn("v6 child restart failed", "tag", state.tag, "err", redactError(e.redactorForInbound(state.spec, state.resolved, users), writeErr))
			}
			if backoff < 30*time.Second {
				backoff *= 2
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
			}
		}
	}
}

func (e *Engine) stopInbound(state *inboundState) error {
	e.mu.Lock()
	p := state.process
	state.process = nil
	e.mu.Unlock()
	if p == nil {
		return nil
	}
	return p.stop(3 * time.Second)
}
func (e *Engine) DelInbound(tag string) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	e.mu.Lock()
	state := e.inbounds[tag]
	e.mu.Unlock()
	if state == nil {
		return nil
	}
	state.reloadMu.Lock()
	defer state.reloadMu.Unlock()
	e.mu.Lock()
	if e.inbounds[tag] != state {
		e.mu.Unlock()
		return nil
	}
	state.stopping = true
	e.mu.Unlock()
	_ = e.stopInbound(state)
	e.mu.Lock()
	if e.inbounds[tag] == state {
		delete(e.inbounds, tag)
	}
	mergePendingMap(e.ensureCarryLocked(tag), state.pending)
	state.pending = make(map[uint64]core.UserTraffic)
	e.mu.Unlock()
	return os.RemoveAll(state.dir)
}
