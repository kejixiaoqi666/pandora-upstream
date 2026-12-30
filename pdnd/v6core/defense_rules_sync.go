package v6core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeapi/defrules"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/protobuf/proto"
)

type defenseDiskBackup struct {
	state     *inboundState
	levels    []byte
	hadLevels bool
	bundle    []byte
	hadBundle bool
}

func (e *Engine) snapshotDefenseFiles(prefix string) []defenseDiskBackup {
	var out []defenseDiskBackup
	for _, state := range e.matchingInbounds(prefix) {
		b := defenseDiskBackup{state: state}
		if data, err := os.ReadFile(filepath.Join(state.dir, "defense_levels.tab")); err == nil {
			b.levels, b.hadLevels = data, true
		}
		if data, err := os.ReadFile(filepath.Join(state.dir, defenseBundleFilename)); err == nil {
			b.bundle, b.hadBundle = data, true
		}
		out = append(out, b)
	}
	return out
}

func (e *Engine) restoreDefenseFiles(backups []defenseDiskBackup) {
	for _, b := range backups {
		if b.state == nil {
			continue
		}
		levelsPath := filepath.Join(b.state.dir, "defense_levels.tab")
		if b.hadLevels {
			if _, err := WriteSecretFileAtomic(b.state.dir, "defense_levels.tab", b.levels); err != nil {
				e.warnLog("v6 defense levels rollback failed", "tag", b.state.tag, "err", sanitizeFileErr(err))
			}
		} else if err := os.Remove(levelsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			e.warnLog("v6 defense levels rollback remove failed", "tag", b.state.tag, "err", sanitizeFileErr(err))
		}
		bundlePath := filepath.Join(b.state.dir, defenseBundleFilename)
		if b.hadBundle {
			if _, err := WriteSecretFileAtomic(b.state.dir, defenseBundleFilename, b.bundle); err != nil {
				e.warnLog("v6 defense bundle rollback failed", "tag", b.state.tag, "err", sanitizeFileErr(err))
			}
		} else if err := os.Remove(bundlePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			e.warnLog("v6 defense bundle rollback remove failed", "tag", b.state.tag, "err", sanitizeFileErr(err))
		}
	}
}

type appliedBundleBackup struct {
	state      *inboundState
	p          *childProcess
	oldEnv     []byte
	hadOld     bool
	signaled   bool
	rolledBack bool
}

func (e *Engine) pushDefenseBundleToInbound(state *inboundState, envBytes []byte, wantSeq uint64) (appliedBundleBackup, error, bool) {
	state.reloadMu.Lock()
	defer state.reloadMu.Unlock()

	e.mu.Lock()
	if e.inbounds[state.tag] != state || state.stopping || e.stopping {
		e.mu.Unlock()
		return appliedBundleBackup{}, nil, false
	}
	dir := state.dir
	p := state.process
	bundleEnabled := state.defenseBundleEnabled
	expected := state.workerDecision.Effective
	if expected < 1 {
		expected = 1
	}
	if state.defenseReloadNotify == nil {
		state.defenseReloadNotify = make(chan defenseReloadResult, notifyChanCap(expected))
	}
	drainDefenseReloadChan(state.defenseReloadNotify)
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	e.mu.Unlock()

	// 若当前运行子进程在 observe/零基线模式下未带 --defense-bundle 启动，先重启拉起带参数的新进程再热推。
	if p != nil && p.alive() && !bundleEnabled {
		e.mu.Lock()
		prevSkip := state.defenseSkipReplay
		state.defenseSkipReplay = false
		e.mu.Unlock()
		if err := e.restartInboundProcessLocked(state); err != nil {
			e.mu.Lock()
			state.defenseSkipReplay = prevSkip
			e.mu.Unlock()
			return appliedBundleBackup{}, err, false
		}
		e.mu.Lock()
		if e.inbounds[state.tag] != state || state.stopping || e.stopping {
			e.mu.Unlock()
			return appliedBundleBackup{}, nil, false
		}
		p = state.process
		drainDefenseReloadChan(state.defenseReloadNotify)
		e.mu.Unlock()
	}

	bundlePath := filepath.Join(dir, defenseBundleFilename)
	oldEnv, readErr := os.ReadFile(bundlePath)
	hadOld := false
	switch {
	case readErr == nil:
		hadOld = true
	case errors.Is(readErr, os.ErrNotExist):
		hadOld = false
	default:
		return appliedBundleBackup{}, fmt.Errorf("read existing defense bundle: %s", sanitizeFileErr(readErr)), false
	}
	if _, err := WriteSecretFileAtomic(dir, defenseBundleFilename, envBytes); err != nil {
		return appliedBundleBackup{}, fmt.Errorf("write defense bundle: %s", sanitizeFileErr(err)), false
	}
	backup := appliedBundleBackup{state: state, p: p, oldEnv: oldEnv, hadOld: hadOld}
	if p == nil || !p.alive() {
		return backup, nil, false
	}
	if err := p.signal(sigHUP); err != nil {
		backup.signaled = true
		if rbErr := e.rollbackDefenseBundleHeld(backup); rbErr != nil {
			e.warnLog("v6 defense signal rollback failed", "tag", state.tag, "err", sanitizeFileErr(rbErr))
		}
		backup.rolledBack = true
		return backup, err, false
	}
	backup.signaled = true
	err, breaker := waitDefenseReloadACKs(ctx, p, state.defenseReloadNotify, expected, wantSeq, defenseReloadTimeout)
	if err != nil {
		// 仍在 state.reloadMu 内隔离并回滚重启该入站，杜绝放锁后并发 reloadUsers 读到在途回执。
		if rbErr := e.rollbackDefenseBundleHeld(backup); rbErr != nil {
			e.warnLog("v6 defense reload rollback failed", "tag", state.tag, "err", sanitizeFileErr(rbErr))
		}
		backup.rolledBack = true
		return backup, err, breaker
	}
	// 释放 state.reloadMu 之前排空同一次 SIGHUP 连带触发的 users_reload 行；
	// 未排空时严禁直接放锁，必须在持锁下强制重启隔离旧子进程管道。
	if !drainTrailingUsersReload(ctx, p, state.reloadNotify, expected, defenseTrailingUsersWait) {
		rbErr := e.rollbackDefenseBundleHeld(backup)
		backup.rolledBack = true
		if rbErr != nil {
			e.warnLog("v6 defense trailing users_reload rollback failed", "tag", state.tag, "err", sanitizeFileErr(rbErr))
		}
		return backup, errors.Join(errors.New("v6 defense reload trailing users_reload drain timed out"), rbErr), false
	}
	e.mu.Lock()
	if e.inbounds[state.tag] == state && state.process == p {
		state.defenseAppliedSeq = wantSeq
		state.defenseSkipReplay = false
	}
	e.mu.Unlock()
	return backup, nil, false
}

// rollbackDefenseBundleAndRestart 恢复磁盘上的上次已提交快照（无基线则删文件），
// 并对已发过 SIGHUP 的入站强制重启子进程以重建整组一致基线，杜绝低序号 SIGHUP 降级失效。
func (e *Engine) rollbackDefenseBundleAndRestart(backup appliedBundleBackup) error {
	state := backup.state
	if state == nil {
		return nil
	}
	state.reloadMu.Lock()
	defer state.reloadMu.Unlock()
	return e.rollbackDefenseBundleHeld(backup)
}

// rollbackDefenseBundleHeld 在调用方已持有 e.applyMu 与 state.reloadMu 时执行回滚与重启。
// 若按旧基线重启失败，则删文件归零安全基线并尝试干净重启，绝不留半成品存活子进程。
func (e *Engine) rollbackDefenseBundleHeld(backup appliedBundleBackup) error {
	state := backup.state
	if state == nil {
		return nil
	}
	e.mu.Lock()
	if e.inbounds[state.tag] != state || state.stopping || e.stopping {
		e.mu.Unlock()
		return nil
	}
	dir := state.dir
	e.mu.Unlock()

	bundlePath := filepath.Join(dir, defenseBundleFilename)
	var fileErr error
	if backup.hadOld {
		if _, err := WriteSecretFileAtomic(dir, defenseBundleFilename, backup.oldEnv); err != nil {
			fileErr = fmt.Errorf("rollback write defense bundle: %s", sanitizeFileErr(err))
			e.warnLog("v6 defense bundle rollback write failed", "tag", state.tag, "err", sanitizeFileErr(err))
		}
	} else if err := os.Remove(bundlePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		fileErr = fmt.Errorf("rollback remove defense bundle: %s", sanitizeFileErr(err))
		e.warnLog("v6 defense bundle rollback remove failed", "tag", state.tag, "err", sanitizeFileErr(err))
	}
	if !backup.signaled {
		return fileErr
	}
	restartErr := e.restartInboundProcessLocked(state)
	if restartErr == nil {
		return fileErr
	}
	e.warnLog("v6 defense rollback restart failed, resetting to zero baseline", "tag", state.tag, "err", sanitizeFileErr(restartErr))
	if rmErr := os.Remove(bundlePath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		e.warnLog("v6 defense zero-baseline remove bundle failed", "tag", state.tag, "err", sanitizeFileErr(rmErr))
	}
	e.mu.Lock()
	state.defenseAppliedSeq = 0
	state.defenseSkipReplay = true
	e.mu.Unlock()
	cleanErr := e.restartInboundProcessLocked(state)
	if cleanErr != nil {
		e.warnLog("v6 defense zero-baseline clean restart failed", "tag", state.tag, "err", sanitizeFileErr(cleanErr))
	}
	return errors.Join(fileErr, restartErr, cleanErr)
}

// syncDefenseModeToggleLocked 在 enforceRules 真/假切换时清理或恢复受影响入站的规则文件并重启子进程。
// 调用方必须持有 e.applyMu。
func (e *Engine) syncDefenseModeToggleLocked(prefix string, nowEnforce, hasUnexpiredSnap bool) error {
	targets := e.matchingInbounds(prefix)
	var errs []error
	for _, state := range targets {
		state.reloadMu.Lock()
		e.mu.Lock()
		if e.inbounds[state.tag] != state || state.stopping || e.stopping {
			e.mu.Unlock()
			state.reloadMu.Unlock()
			continue
		}
		dir := state.dir
		appliedSeq := state.defenseAppliedSeq
		bundleEnabled := state.defenseBundleEnabled
		p := state.process
		e.mu.Unlock()

		bundlePath := filepath.Join(dir, defenseBundleFilename)
		if !nowEnforce {
			_, statErr := os.Stat(bundlePath)
			hadFile := statErr == nil
			if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
				e.warnLog("v6 defense disable stat bundle failed", "tag", state.tag, "err", sanitizeFileErr(statErr))
				errs = append(errs, fmt.Errorf("stat defense bundle: %s", sanitizeFileErr(statErr)))
			}
			if hadFile {
				if err := os.Remove(bundlePath); err != nil && !errors.Is(err, os.ErrNotExist) {
					e.warnLog("v6 defense disable remove bundle failed", "tag", state.tag, "err", sanitizeFileErr(err))
					errs = append(errs, fmt.Errorf("remove defense bundle: %s", sanitizeFileErr(err)))
				}
			}
			if (hadFile || appliedSeq > 0 || bundleEnabled) && p != nil {
				if err := e.restartInboundProcessLocked(state); err != nil {
					errs = append(errs, err)
				}
			}
		} else if (hasUnexpiredSnap || !bundleEnabled) && p != nil {
			e.mu.Lock()
			prevSkip := state.defenseSkipReplay
			state.defenseSkipReplay = false
			e.mu.Unlock()
			if err := e.restartInboundProcessLocked(state); err != nil {
				e.mu.Lock()
				state.defenseSkipReplay = prevSkip
				e.mu.Unlock()
				errs = append(errs, err)
			}
		}
		state.reloadMu.Unlock()
	}
	return errors.Join(errs...)
}

// restartInboundProcessLocked 在 e.applyMu 与 state.reloadMu 均已持有时重启指定入站子进程，
// 保留已提交 usersRaw 与防御基线，重置 epoch 与统计偏移，并在成功后拉起新的 watchInbound。
func (e *Engine) restartInboundProcessLocked(state *inboundState) error {
	e.mu.Lock()
	if e.inbounds[state.tag] != state || state.stopping || e.stopping {
		e.mu.Unlock()
		return nil
	}
	hasSpec := state.spec != nil
	if !hasSpec {
		e.mu.Unlock()
		_ = e.stopInbound(state)
		e.mu.Lock()
		state.defenseAppliedSeq = 0
		e.mu.Unlock()
		return nil
	}
	state.starting = true
	state.defenseAppliedSeq = 0
	state.defenseBundleEnabled = false
	e.mu.Unlock()

	_ = e.stopInbound(state)

	e.mu.Lock()
	if e.inbounds[state.tag] != state || state.stopping || e.stopping {
		state.starting = false
		e.mu.Unlock()
		return nil
	}
	foldDefenseStatsOffset(state)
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
	state.onlineRoundActive = false
	state.onlineRoundBySource = nil
	state.onlineBySource = nil
	drainReloadChan(state.reloadNotify)
	drainDefenseReloadChan(state.defenseReloadNotify)
	raw := append([]byte(nil), state.usersRaw...)
	dir := state.dir
	e.mu.Unlock()

	usersPath, writeErr := WriteSecretFileAtomic(dir, "users.tab", raw)
	if writeErr != nil {
		e.mu.Lock()
		state.starting = false
		e.mu.Unlock()
		e.warnLog("v6 defense restart write users failed", "tag", state.tag, "err", sanitizeFileErr(writeErr))
		return fmt.Errorf("write users for restart: %s", sanitizeFileErr(writeErr))
	}
	startErr := e.startInbound(state, usersPath)
	e.mu.Lock()
	state.starting = false
	active := e.inbounds[state.tag] == state && !state.stopping && !e.stopping && state.process != nil
	e.mu.Unlock()
	if startErr != nil {
		e.warnLog("v6 defense restart child failed", "tag", state.tag, "err", sanitizeFileErr(startErr))
		return startErr
	}
	if active {
		go e.watchInbound(state)
	}
	return nil
}

type defenseLaunchPlan struct {
	args          []string
	deltas        [][]byte
	snapSeq       uint64
	wroteSnap     bool
	bundleEnabled bool
}

func (e *Engine) prepareDefenseArgs(tag, dir string, args []string, skipDefense bool) (defenseLaunchPlan, error) {
	if e.opts.DisableDefenseFlags {
		return defenseLaunchPlan{args: args}, nil
	}
	now := time.Now()
	dm := e.defenseMgr()
	var pinHex string
	var settings core.PanelDefenseSettings
	var hasSettings bool
	var snapEnv []byte
	var snapSeq uint64
	var deltas [][]byte
	enforceRules := !skipDefense
	canReplay := false
	dm.mu.Lock()
	for _, c := range dm.consumers {
		if !scopeMatchesTag(c.prefix, tag) {
			continue
		}
		if c.pubHex != "" && pinHex == "" {
			pinHex = c.pubHex
		}
		if c.hasSettings && !hasSettings {
			settings, hasSettings = c.settings, true
		}
		if !c.enforceRulesEnabledAt(now) {
			enforceRules = false
		}
		if len(c.lastSnapshotEnv) > 0 && len(snapEnv) == 0 {
			canReplay = c.chainCanReplay(now)
			snapEnv = append([]byte(nil), c.lastSnapshotEnv...)
			snapSeq = c.lastSnapshotSeq
			for _, d := range c.deltaEnvs {
				deltas = append(deltas, append([]byte(nil), d...))
			}
		}
	}
	dm.mu.Unlock()
	if hasSettings && supportsDefenseLevels(e.opts.BinPath) {
		levels := []string{settings.Level2, settings.Level3, settings.Level4, settings.Level5}
		enforceRules = false
		for _, level := range levels {
			if !skipDefense && effectiveDefenseMode(settings.Mode, level) != "off" {
				enforceRules = true
				break
			}
		}
	}

	bundlePath := filepath.Join(dir, defenseBundleFilename)
	shouldWrite := enforceRules && canReplay && len(snapEnv) > 0
	if shouldWrite {
		if _, err := WriteSecretFileAtomic(dir, defenseBundleFilename, snapEnv); err != nil {
			return defenseLaunchPlan{}, fmt.Errorf("write defense bundle: %s", sanitizeFileErr(err))
		}
	} else {
		if err := os.Remove(bundlePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			e.warnLog("v6 defense remove stale bundle failed", "tag", tag, "err", sanitizeFileErr(err))
		}
		deltas = nil
		snapSeq = 0
	}
	out := append([]string(nil), args...)
	levelsPath := filepath.Join(dir, "defense_levels.tab")
	if supportsDefenseLevels(e.opts.BinPath) && hasSettings {
		levels := fmt.Sprintf("L2=%s\nL3=%s\nL4=%s\nL5=%s\n",
			effectiveDefenseMode(settings.Mode, settings.Level2), effectiveDefenseMode(settings.Mode, settings.Level3),
			effectiveDefenseMode(settings.Mode, settings.Level4), effectiveDefenseMode(settings.Mode, settings.Level5))
		if _, err := WriteSecretFileAtomic(dir, "defense_levels.tab", []byte(levels)); err != nil {
			return defenseLaunchPlan{}, fmt.Errorf("write defense levels: %s", sanitizeFileErr(err))
		}
		out = append(out, "--defense-levels-file", levelsPath)
	} else {
		_ = os.Remove(levelsPath)
	}
	out = append(out,
		"--defense-telemetry",
		"--defense-telemetry-interval-s", defenseTelemetryIntervalSec,
	)
	// 非 enforce 模式（或零基线安全重启）完全不传 --defense-bundle 与 --defense-pin-pubkey。
	if enforceRules {
		out = append(out, "--defense-bundle", bundlePath)
		if pinHex != "" {
			out = append(out, "--defense-pin-pubkey", pinHex)
		}
	}
	return defenseLaunchPlan{
		args:          out,
		deltas:        deltas,
		snapSeq:       snapSeq,
		wroteSnap:     shouldWrite,
		bundleEnabled: enforceRules,
	}, nil
}

// verifyStartupDefenseACK 在启动写入了快照时核验子进程 defense_reload ok=1 seq==snapSeq ACK。
// 失败时记录脱敏告警、删除坏文件、置 defenseAppliedSeq=0 并返回错误。
func (e *Engine) verifyStartupDefenseACK(ctx context.Context, state *inboundState, p *childProcess, snapSeq uint64) error {
	e.mu.Lock()
	dir := state.dir
	expected := state.workerDecision.Effective
	if expected < 1 {
		expected = 1
	}
	ch := state.defenseReloadNotify
	e.mu.Unlock()
	if err, _ := waitDefenseReloadACKs(ctx, p, ch, expected, snapSeq, defenseReloadTimeout); err != nil {
		e.warnLog("v6 defense startup snapshot ACK failed", "tag", state.tag, "want_seq", snapSeq, "err", sanitizeFileErr(err))
		if rmErr := os.Remove(filepath.Join(dir, defenseBundleFilename)); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			e.warnLog("v6 defense remove bad startup bundle failed", "tag", state.tag, "err", sanitizeFileErr(rmErr))
		}
		e.mu.Lock()
		if e.inbounds[state.tag] == state && state.process == p {
			state.defenseAppliedSeq = 0
		}
		e.mu.Unlock()
		return err
	}
	e.mu.Lock()
	if e.inbounds[state.tag] == state && state.process == p {
		state.defenseAppliedSeq = snapSeq
	}
	e.mu.Unlock()
	return nil
}

// replayDefenseDeltas 在调用方已持有 state.reloadMu 时依次重放增量规则；
// 每次 SIGHUP 后排空连带的 users_reload 行，任一增量失败或排空超时即置 defenseAppliedSeq=0 并返回错误。
func (e *Engine) replayDefenseDeltas(state *inboundState, p *childProcess, deltas [][]byte) error {
	if len(deltas) == 0 || p == nil || !p.alive() {
		return nil
	}
	e.mu.Lock()
	dir := state.dir
	expected := state.workerDecision.Effective
	if expected < 1 {
		expected = 1
	}
	if state.defenseReloadNotify == nil {
		state.defenseReloadNotify = make(chan defenseReloadResult, notifyChanCap(expected))
	}
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	e.mu.Unlock()

	resetSeq := func() {
		e.mu.Lock()
		if e.inbounds[state.tag] == state && state.process == p {
			state.defenseAppliedSeq = 0
		}
		e.mu.Unlock()
	}
	for _, env := range deltas {
		if !p.alive() {
			resetSeq()
			return errors.New("v6 defense delta replay interrupted: child exited")
		}
		var wantSeq uint64
		var msg nodev1.DefenseRules
		if proto.Unmarshal(env, &msg) == nil {
			if b, err := defrules.Decode(msg.GetBundle()); err == nil {
				wantSeq = b.Seq
			}
		}
		drainDefenseReloadChan(state.defenseReloadNotify)
		if _, err := WriteSecretFileAtomic(dir, defenseBundleFilename, env); err != nil {
			e.warnLog("v6 defense delta replay write failed", "tag", state.tag, "err", sanitizeFileErr(err))
			resetSeq()
			return fmt.Errorf("write defense delta: %s", sanitizeFileErr(err))
		}
		if err := p.signal(sigHUP); err != nil {
			e.warnLog("v6 defense delta replay signal failed", "tag", state.tag, "err", sanitizeFileErr(err))
			resetSeq()
			return err
		}
		if err, _ := waitDefenseReloadACKs(ctx, p, state.defenseReloadNotify, expected, wantSeq, defenseReloadTimeout); err != nil {
			e.warnLog("v6 defense delta replay failed", "tag", state.tag, "want_seq", wantSeq, "err", sanitizeFileErr(err))
			resetSeq()
			return err
		}
		if !drainTrailingUsersReload(ctx, p, state.reloadNotify, expected, defenseTrailingUsersWait) {
			e.warnLog("v6 defense delta replay trailing users_reload drain timed out", "tag", state.tag, "want_seq", wantSeq)
			resetSeq()
			return errors.New("v6 defense delta replay trailing users_reload drain timed out")
		}
		e.mu.Lock()
		if e.inbounds[state.tag] == state && state.process == p {
			state.defenseAppliedSeq = wantSeq
		}
		e.mu.Unlock()
	}
	return nil
}
