package v6core

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeapi/defrules"
	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
	"google.golang.org/protobuf/proto"
)

const (
	defenseBundleFilename       = "defense_bundle.pb"
	defenseReloadTimeout        = 5 * time.Second
	defenseDrainFlushWait       = 250 * time.Millisecond
	defenseTrailingUsersWait    = 500 * time.Millisecond
	defenseTelemetryIntervalSec = "5"
)

var (
	errV6RulesNoKey      = errors.New("rules: 还没钉住面板的签名公钥，且这次也没带")
	errV6RulesKeyChanged = errors.New("rules: 面板的签名公钥与已钉住的不一致")
	errV6RulesKeyID      = errors.New("rules: key_id 与公钥对不上")

	// defenseLevelsProbe 可由单测替换；生产探测结果按二进制路径缓存，避免每次起入站都执行 --help。
	defenseLevelsProbe = probeDefenseLevels
	defenseLevelsCache sync.Map
)

// WarmupDefenseLevels 在启动阶段探测一次，确保运行期只命中缓存，不同步 fork 外部命令。
func WarmupDefenseLevels(bin string) bool { return supportsDefenseLevels(bin) }

func probeDefenseLevels(bin string) bool {
	// 测试辅助脚本和 Go 测试二进制的 --help 可能启动真实子流程，不能把探测变成副作用。
	if strings.HasSuffix(bin, ".sh") || strings.HasSuffix(bin, ".test") {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	out, _ := exec.CommandContext(ctx, bin, "--help").CombinedOutput()
	return strings.Contains(string(out), "--defense-levels-file")
}

func supportsDefenseLevels(bin string) bool {
	if v, ok := defenseLevelsCache.Load(bin); ok {
		return v.(bool)
	}
	ok := defenseLevelsProbe(bin)
	actual, _ := defenseLevelsCache.LoadOrStore(bin, ok)
	return actual.(bool)
}

type v6DefenseConsumer struct {
	prefix              string
	settings            core.PanelDefenseSettings
	hasSettings         bool
	pub                 ed25519.PublicKey
	pubHex              string
	lastSnapshotEnv     []byte
	lastSnapshotSeq     uint64
	deltaEnvs           [][]byte
	rulesSeq            uint64
	entries             map[uint64]defrules.Entry
	chainMinExpiry      time.Time
	precheckRejected    uint64
	childReloadRejected uint64
	breakerTrips        uint64
	registered          bool
	lastDrain           time.Time
	pending             map[defenseBucketKey]*core.DefenseBucket
	dropped             uint64
}

func (c *v6DefenseConsumer) enforceRulesEnabledAt(now time.Time) bool {
	return c.enforceRulesForEntries(c.entries, now)
}

func (c *v6DefenseConsumer) enforceRulesForEntries(entries map[uint64]defrules.Entry, now time.Time) bool {
	if !c.hasSettings {
		// 兼容未调用 ApplyPanelDefense 直接推送规则包的场景：未收到设置前允许已签发规则包生效。
		return true
	}
	l4 := effectiveDefenseMode(c.settings.Mode, c.settings.Level4) == "enforce"
	l5 := effectiveDefenseMode(c.settings.Mode, c.settings.Level5) == "enforce"
	if !l4 && !l5 {
		return false
	}
	for _, entry := range entries {
		if !now.Before(entry.Deadline) {
			continue
		}
		if entry.Level == defrules.LevelTemp && !l4 {
			return false
		}
		if entry.Level == defrules.LevelLong && !l5 {
			return false
		}
	}
	return true
}

func bundleEnabledForEntries(c *v6DefenseConsumer, entries map[uint64]defrules.Entry, now time.Time, levelsSupported bool) bool {
	if !c.hasSettings {
		return true
	}
	seen := false
	allEnforce := true
	anyActive := false
	for _, entry := range entries {
		if !now.Before(entry.Deadline) {
			continue
		}
		seen = true
		level := c.settings.Level5
		if entry.Level == defrules.LevelTemp {
			level = c.settings.Level4
		}
		mode := effectiveDefenseMode(c.settings.Mode, level)
		if mode == "off" {
			if !levelsSupported {
				return false
			}
			continue
		}
		anyActive = true
		if mode != "enforce" {
			allEnforce = false
		}
	}
	if !seen {
		for _, level := range []string{c.settings.Level2, c.settings.Level3, c.settings.Level4, c.settings.Level5} {
			mode := effectiveDefenseMode(c.settings.Mode, level)
			if mode != "off" {
				anyActive = true
			}
			if mode != "enforce" {
				allEnforce = false
			}
		}
	}
	return anyActive && (levelsSupported || allEnforce)
}

func (c *v6DefenseConsumer) chainCanReplay(now time.Time) bool {
	if len(c.lastSnapshotEnv) == 0 {
		return false
	}
	return c.chainMinExpiry.IsZero() || now.Before(c.chainMinExpiry)
}

type v6DefenseManager struct {
	// 全局唯一锁序：Engine.applyMu -> state.reloadMu -> Engine.mu -> mu。
	mu        sync.Mutex
	consumers map[string]*v6DefenseConsumer
}

func newV6DefenseManager() *v6DefenseManager {
	return &v6DefenseManager{
		consumers: make(map[string]*v6DefenseConsumer),
	}
}

func (e *Engine) defenseMgr() *v6DefenseManager {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.defense == nil {
		e.defense = newV6DefenseManager()
	}
	return e.defense
}

func (dm *v6DefenseManager) getOrCreateLocked(consumer string) *v6DefenseConsumer {
	c := dm.consumers[consumer]
	if c == nil {
		c = &v6DefenseConsumer{
			prefix:  consumerScopePrefix(consumer),
			entries: make(map[uint64]defrules.Entry),
			pending: make(map[defenseBucketKey]*core.DefenseBucket),
		}
		dm.consumers[consumer] = c
	}
	return c
}

// ApplyPanelDefense 实现 core.DefenseController：校验并记录面板开关设置，忽略乱序旧修订；
// 当 enforceRules 切换时同步清理或恢复受影响入站的规则快照并重启子进程。
func (e *Engine) ApplyPanelDefense(consumer string, s core.PanelDefenseSettings) error {
	if err := validateDefenseMode("mode", s.Mode); err != nil {
		return err
	}
	if err := validateDefenseMode("level2", s.Level2); err != nil {
		return err
	}
	if err := validateDefenseMode("level3", s.Level3); err != nil {
		return err
	}
	if err := validateDefenseMode("level4", s.Level4); err != nil {
		return err
	}
	if err := validateDefenseMode("level5", s.Level5); err != nil {
		return err
	}
	e.applyMu.Lock()
	defer e.applyMu.Unlock()

	now := time.Now()
	dm := e.defenseMgr()
	dm.mu.Lock()
	c := dm.getOrCreateLocked(consumer)
	if c.hasSettings && s.Revision < c.settings.Revision {
		dm.mu.Unlock()
		return nil
	}
	oldSettings := c.settings
	oldHasSettings := c.hasSettings
	levelsSupported := supportsDefenseLevels(e.opts.BinPath)
	wasEnforce := bundleEnabledForEntries(c, c.entries, now, levelsSupported)
	c.settings = s
	c.hasSettings = true
	nowEnforce := bundleEnabledForEntries(c, c.entries, now, levelsSupported)
	prefix := c.prefix
	hasUnexpiredSnap := c.chainCanReplay(now)
	settingsChanged := !oldHasSettings || oldSettings != s
	dm.mu.Unlock()

	var diskBackup []defenseDiskBackup
	if wasEnforce != nowEnforce || (levelsSupported && settingsChanged) {
		diskBackup = e.snapshotDefenseFiles(prefix)
		if err := e.syncDefenseModeToggleLocked(prefix, nowEnforce, hasUnexpiredSnap || (levelsSupported && settingsChanged)); err != nil {
			// 切换失败时先回退内存与磁盘，再用旧设置重建子进程基线，避免三者分裂。
			dm.mu.Lock()
			c = dm.getOrCreateLocked(consumer)
			c.settings = oldSettings
			c.hasSettings = oldHasSettings
			dm.mu.Unlock()
			e.restoreDefenseFiles(diskBackup)
			recoverErr := e.syncDefenseModeToggleLocked(prefix, wasEnforce, hasUnexpiredSnap)
			return errors.Join(err, recoverErr)
		}
	}
	return nil
}

func (dm *v6DefenseManager) recordPrecheckReject(consumer string, breaker bool) {
	dm.mu.Lock()
	c := dm.getOrCreateLocked(consumer)
	c.precheckRejected++
	if breaker {
		c.breakerTrips++
	}
	dm.mu.Unlock()
}

func (dm *v6DefenseManager) recordChildRuleReject(consumer string, breaker bool) {
	dm.mu.Lock()
	c := dm.getOrCreateLocked(consumer)
	c.childReloadRejected++
	if breaker {
		c.breakerTrips++
	}
	dm.mu.Unlock()
}

// ApplyPanelRules 实现 core.DefenseRuleController：验签、解码、候选表校验，再原子写入子进程并等待全部 worker ACK。
func (e *Engine) ApplyPanelRules(consumer string, r core.PanelDefenseRules) (core.RulesResult, error) {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()

	dm := e.defenseMgr()
	now := time.Now()
	prefix := consumerScopePrefix(consumer)

	// 第一步：公钥长度、key_id 与 TOFU 钉扎校验（不提前提交状态）。
	dm.mu.Lock()
	c := dm.getOrCreateLocked(consumer)
	pinnedPub := append(ed25519.PublicKey(nil), c.pub...)
	curSeq := c.rulesSeq
	curEntries := make(map[uint64]defrules.Entry, len(c.entries))
	for id, entry := range c.entries {
		curEntries[id] = entry
	}
	dm.mu.Unlock()

	var effPub ed25519.PublicKey
	if len(r.PublicKey) != 0 {
		if len(r.PublicKey) != ed25519.PublicKeySize {
			dm.recordPrecheckReject(consumer, false)
			return core.RulesResult{}, fmt.Errorf("rules: 公钥长度 %d", len(r.PublicKey))
		}
		if r.KeyID != defrules.KeyID(r.PublicKey) {
			dm.recordPrecheckReject(consumer, false)
			return core.RulesResult{}, errV6RulesKeyID
		}
		if len(pinnedPub) != 0 && !pinnedPub.Equal(ed25519.PublicKey(r.PublicKey)) {
			dm.recordPrecheckReject(consumer, false)
			return core.RulesResult{}, errV6RulesKeyChanged
		}
		effPub = append(ed25519.PublicKey(nil), r.PublicKey...)
	} else {
		if len(pinnedPub) == 0 {
			dm.recordPrecheckReject(consumer, false)
			return core.RulesResult{}, errV6RulesNoKey
		}
		if r.KeyID != "" && r.KeyID != defrules.KeyID(pinnedPub) {
			dm.recordPrecheckReject(consumer, false)
			return core.RulesResult{}, errV6RulesKeyID
		}
		effPub = pinnedPub
	}

	// 空 bundle 表示仅同步并钉扎公钥。
	if len(r.Bundle) == 0 {
		dm.mu.Lock()
		c = dm.getOrCreateLocked(consumer)
		if len(c.pub) == 0 {
			c.pub = effPub
			c.pubHex = hex.EncodeToString(effPub)
		}
		res := core.RulesResult{Seq: c.rulesSeq, Rules: len(c.entries)}
		dm.mu.Unlock()
		return res, nil
	}

	// 第二步：Ed25519 验签、严格解码、在副本上验证 seq / base_seq / 条数上限 / 断路器。
	if err := defrules.Verify(effPub, r.Bundle, r.Signature); err != nil {
		dm.recordPrecheckReject(consumer, false)
		return core.RulesResult{}, err
	}
	bundle, err := defrules.Decode(r.Bundle)
	if err != nil {
		dm.recordPrecheckReject(consumer, false)
		return core.RulesResult{}, err
	}
	nextEntries, _, res, err := buildCandidateRules(curEntries, curSeq, bundle, now)
	if err != nil {
		if !errors.Is(err, defrules.ErrStale) {
			var be *defrules.BreakerError
			dm.recordPrecheckReject(consumer, errors.As(err, &be))
		}
		return core.RulesResult{}, err
	}

	envKeyID := r.KeyID
	if envKeyID == "" {
		envKeyID = defrules.KeyID(effPub)
	}
	envPub := r.PublicKey
	if len(envPub) == 0 {
		envPub = effPub
	}
	envBytes, err := proto.Marshal(&nodev1.DefenseRules{
		Bundle:    r.Bundle,
		Signature: r.Signature,
		KeyId:     envKeyID,
		PublicKey: envPub,
	})
	if err != nil {
		dm.recordPrecheckReject(consumer, false)
		return core.RulesResult{}, err
	}

	// 第三步：仅在 enforceRules 对候选规则表全部生效时下发至子进程；
	// 任一入站失败对所有已 signaled 且尚未回滚的入站恢复快照并重启重建一致基线。
	dm.mu.Lock()
	consumerState := dm.getOrCreateLocked(consumer)
	enforceRules := bundleEnabledForEntries(consumerState, nextEntries, now, supportsDefenseLevels(e.opts.BinPath))
	dm.mu.Unlock()
	if enforceRules {
		targets := e.matchingInbounds(prefix)
		applied := make([]appliedBundleBackup, 0, len(targets))
		for _, state := range targets {
			backup, applyErr, breakerTripped := e.pushDefenseBundleToInbound(state, envBytes, bundle.Seq)
			if applyErr != nil {
				if backup.state != nil && !backup.rolledBack {
					if rbErr := e.rollbackDefenseBundleAndRestart(backup); rbErr != nil {
						e.warnLog("v6 defense rollback restart failed", "tag", backup.state.tag, "err", sanitizeFileErr(rbErr))
					}
				}
				for i := len(applied) - 1; i >= 0; i-- {
					if !applied[i].rolledBack {
						if rbErr := e.rollbackDefenseBundleAndRestart(applied[i]); rbErr != nil {
							e.warnLog("v6 defense rollback restart failed", "tag", applied[i].state.tag, "err", sanitizeFileErr(rbErr))
						}
					}
				}
				if !errors.Is(applyErr, defrules.ErrStale) {
					if backup.signaled {
						dm.recordChildRuleReject(consumer, breakerTripped)
					} else {
						dm.recordPrecheckReject(consumer, breakerTripped)
					}
				}
				return core.RulesResult{}, applyErr
			}
			if backup.state != nil {
				applied = append(applied, backup)
			}
		}
	}

	// 第四步：所有匹配入站均确认后提交 Go 侧规则表与重启重放链。
	dm.mu.Lock()
	c = dm.getOrCreateLocked(consumer)
	if len(c.pub) == 0 {
		c.pub = effPub
		c.pubHex = hex.EncodeToString(effPub)
	}
	c.entries = nextEntries
	c.rulesSeq = bundle.Seq
	c.chainMinExpiry = updateChainMinExpiry(c.chainMinExpiry, bundle, now)
	if bundle.Kind == defrules.Snapshot {
		c.lastSnapshotEnv = append([]byte(nil), envBytes...)
		c.lastSnapshotSeq = bundle.Seq
		c.deltaEnvs = nil
	} else {
		c.deltaEnvs = append(c.deltaEnvs, append([]byte(nil), envBytes...))
	}
	dm.mu.Unlock()
	if !enforceRules {
		res.Rules = 0
	}
	return res, nil
}

func activeDenyRulesCountForSettings(c *v6DefenseConsumer, now time.Time) uint32 {
	if c == nil || len(c.entries) == 0 {
		return 0
	}
	if !c.hasSettings {
		return activeDenyRulesCount(c.entries, now)
	}
	filtered := make(map[uint64]defrules.Entry, len(c.entries))
	for id, entry := range c.entries {
		if !now.Before(entry.Deadline) {
			continue
		}
		level := c.settings.Level5
		if entry.Level == defrules.LevelTemp {
			level = c.settings.Level4
		}
		if effectiveDefenseMode(c.settings.Mode, level) == "enforce" {
			filtered[id] = entry
		}
	}
	return activeDenyRulesCount(filtered, now)
}

func (e *Engine) matchingInbounds(prefix string) []*inboundState {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]*inboundState, 0, len(e.inbounds))
	for tag, state := range e.inbounds {
		if state != nil && !state.stopping && !e.stopping && scopeMatchesTag(prefix, tag) {
			out = append(out, state)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].tag < out[j].tag })
	return out
}

func (e *Engine) commitDefense(tag string, epoch uint64, snap defenseSnapshot) {
	e.mu.Lock()
	state := e.inbounds[tag]
	if state == nil || state.epoch != epoch || snap.Epoch != epoch {
		e.mu.Unlock()
		return
	}
	if state.defenseStatsBySource == nil {
		state.defenseStatsBySource = make(map[string]defenseStatsCounters)
	}
	state.defenseStatsBySource[snap.SourceID] = defenseStatsCounters{
		ruleDrops:     snap.RuleDrops,
		wouldRuleDrop: snap.WouldRuleDrop,
		greyApplied:   snap.GreyApplied,
		wouldGrey:     snap.WouldGrey,
		rulesRejected: snap.RulesRejected,
	}
	state.defenseRecvSeq++
	recvSeq := state.defenseRecvSeq
	notifyCh := state.defenseNotify
	e.mu.Unlock()

	dm := e.defenseMgr()
	dm.mu.Lock()
	for _, c := range dm.consumers {
		if !c.registered || !scopeMatchesTag(c.prefix, tag) {
			continue
		}
		c.dropped += snap.Dropped
		for _, row := range snap.Rows {
			// 必须把子进程协议名替换为 Pandora 入站 tag，以便 ScopedCore 剥离前缀并正确关联节点。
			mergeDefenseBucket(c.pending, tag, row)
		}
	}
	dm.mu.Unlock()
	notifySource(notifyCh, recvSeq, snap.SourceID)
}

func (e *Engine) commitDefenseReload(tag string, epoch uint64, res defenseReloadResult) {
	e.mu.Lock()
	defer e.mu.Unlock()
	state := e.inbounds[tag]
	if state == nil || state.epoch != epoch || state.defenseReloadNotify == nil {
		return
	}
	select {
	case state.defenseReloadNotify <- res:
	default:
	}
}

// DrainDefenseWindow 实现 core.DefenseReporter：首次登记并返回空窗口；后续短促刷新快照并按入站 tag 汇总返回。
func (e *Engine) DrainDefenseWindow(consumer string, now time.Time) core.DefenseWindow {
	dm := e.defenseMgr()
	dm.mu.Lock()
	c := dm.getOrCreateLocked(consumer)
	if !c.registered {
		c.registered = true
		c.lastDrain = now
		dm.mu.Unlock()
		return core.DefenseWindow{
			Start: now,
			End:   now,
			Stats: e.defenseStatsForConsumer(consumer),
		}
	}
	prefix := c.prefix
	dm.mu.Unlock()

	e.flushDefenseSnapshots(prefix, defenseDrainFlushWait)

	dm.mu.Lock()
	c = dm.getOrCreateLocked(consumer)
	start := c.lastDrain
	if start.IsZero() {
		start = now
	}
	c.lastDrain = now
	dropped := c.dropped
	c.dropped = 0
	buckets := make([]core.DefenseBucket, 0, len(c.pending))
	for _, b := range c.pending {
		buckets = append(buckets, *b)
	}
	c.pending = make(map[defenseBucketKey]*core.DefenseBucket)
	dm.mu.Unlock()

	sort.Slice(buckets, func(i, j int) bool {
		if buckets[i].Count != buckets[j].Count {
			return buckets[i].Count > buckets[j].Count
		}
		if buckets[i].Inbound != buckets[j].Inbound {
			return buckets[i].Inbound < buckets[j].Inbound
		}
		if buckets[i].Source != buckets[j].Source {
			return buckets[i].Source < buckets[j].Source
		}
		if buckets[i].Scenario != buckets[j].Scenario {
			return buckets[i].Scenario < buckets[j].Scenario
		}
		return buckets[i].Detail < buckets[j].Detail
	})

	return core.DefenseWindow{
		Start:   start,
		End:     now,
		Buckets: buckets,
		Dropped: dropped,
		Stats:   e.defenseStatsForConsumer(consumer),
	}
}

func (e *Engine) flushDefenseSnapshots(prefix string, wait time.Duration) {
	states := e.matchingInbounds(prefix)
	if len(states) == 0 {
		return
	}
	type waiter struct {
		ch   chan sourceNotify
		want int
	}
	var waiters []waiter
	for _, state := range states {
		e.mu.Lock()
		p := state.process
		want := state.workerDecision.Effective
		if want < 1 {
			want = 1
		}
		if p == nil || !p.alive() {
			e.mu.Unlock()
			continue
		}
		if state.defenseNotify == nil {
			state.defenseNotify = make(chan sourceNotify, notifyChanCap(want))
		}
		drainSourceChan(state.defenseNotify)
		ch := state.defenseNotify
		e.mu.Unlock()
		if p.signal(sigWINCH) == nil {
			waiters = append(waiters, waiter{ch: ch, want: want})
		}
	}
	if len(waiters) == 0 {
		return
	}
	e.mu.Lock()
	ctx := e.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	e.mu.Unlock()
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for _, w := range waiters {
		seen := make(map[string]struct{}, w.want)
		anon := 0
		for len(seen)+anon < w.want {
			select {
			case ev := <-w.ch:
				if ev.sourceID != "" {
					seen[ev.sourceID] = struct{}{}
				} else if w.want == 1 {
					anon++
				}
			case <-ctx.Done():
				return
			case <-deadline.C:
				return
			}
		}
	}
}

func (e *Engine) defenseStatsForConsumer(consumer string) core.DefenseStats {
	now := time.Now()
	dm := e.defenseMgr()
	dm.mu.Lock()
	c := dm.getOrCreateLocked(consumer)
	prefix := c.prefix
	var stats core.DefenseStats
	if c.hasSettings {
		stats.Mode = c.settings.Mode
		stats.EffectiveLevels = fmt.Sprintf("L2=%s,L3=%s,L4=%s,L5=%s", c.settings.Level2, c.settings.Level3, c.settings.Level4, c.settings.Level5)
		stats.AppliedSettingsRevision = c.settings.Revision
	}
	fallbackSeq := c.rulesSeq
	levelsSupported := supportsDefenseLevels(e.opts.BinPath)
	enforceRules := bundleEnabledForEntries(c, c.entries, now, levelsSupported)
	precheckRejected := c.precheckRejected
	childReloadRejected := c.childReloadRejected
	stats.BreakerTrips = c.breakerTrips
	// 按 core/defense.go 契约统计全进程所有 enforceRulesEnabled 为真的 consumer 有效 Deny 规则之和。
	for _, item := range dm.consumers {
		if bundleEnabledForEntries(item, item.entries, now, levelsSupported) {
			stats.RulesActive += activeDenyRulesCountForSettings(item, now)
		}
	}
	dm.mu.Unlock()

	var total defenseStatsCounters
	hasRunning := false
	minAppliedSeq := uint64(0)
	e.mu.Lock()
	for tag, state := range e.inbounds {
		if state == nil || !scopeMatchesTag(prefix, tag) {
			continue
		}
		if !state.stopping && state.process != nil && state.process.alive() {
			if !hasRunning || state.defenseAppliedSeq < minAppliedSeq {
				minAppliedSeq = state.defenseAppliedSeq
				hasRunning = true
			}
		}
		total.add(state.defenseStatsOffset)
		for _, workerCounters := range state.defenseStatsBySource {
			total.add(workerCounters)
		}
	}
	e.mu.Unlock()
	if hasRunning {
		stats.AppliedRulesSeq = minAppliedSeq
	} else if !enforceRules {
		stats.AppliedRulesSeq = 0
	} else {
		stats.AppliedRulesSeq = fallbackSeq
	}
	stats.RuleDrops = total.ruleDrops
	stats.WouldRuleDrop = total.wouldRuleDrop
	stats.GreyApplied = total.greyApplied
	stats.WouldGrey = total.wouldGrey
	// 每次被拒规则包精确计 1，不把多核快照拒收乘以 worker 数叠加。
	stats.RulesRejected = precheckRejected + childReloadRejected
	return stats
}

func (e *Engine) warnLog(msg string, args ...any) {
	if e != nil && e.logger != nil {
		e.logger.Warn(msg, args...)
	}
}

var (
	_ core.DefenseReporter       = (*Engine)(nil)
	_ core.DefenseController     = (*Engine)(nil)
	_ core.DefenseRuleController = (*Engine)(nil)
)
