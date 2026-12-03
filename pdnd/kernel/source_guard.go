package kernel

// 按来源的探测降级引擎（L0-L3，docs/node-defense/DESIGN.md）。
//
// 公网节点天天被扫描：认证不过的连接最终都落进回落或 REALITY 的 dest 转发，握手阶段也会被只建连
// 不说话的连接占 goroutine 与 fd。这里按来源累计「信号」的加权分数，分数决定级别，级别决定处置：
//
//	L0 观察  任何连接，只计数
//	L1 关注  分数 ≥ 5，记入画像（面板可见），不动连接
//	L2 降级  分数 ≥ 30，握手并发 128→4，回落并发 32→2 并加令牌桶
//	L3 拖延  分数 ≥ 100，认证前的连接固定延迟后才开始握手，占 goroutine 有上限
//
// 设计上不会碰到正常用户：
//
//   - 只管认证之前。认证通过的连接不经过这里，已建立的会话不受任何影响（I1）。
//   - 认证成功过的来源（markGood）七天内完全免限，共享出口里有真用户就不会被同出口的扫描连累。
//   - 分数按 10 分钟半衰期衰减，停手后自己恢复，没有黑名单。
//   - 键与设备口径一致：IPv4 单地址，IPv6 取 /64。
//   - UDP 来源在握手校验前可伪造，只计观察（I10），不参与升级。
//   - 每一级有 off / monitor / enforce 三态（defense_config.go）；monitor 只计「本来会怎么处置」。
//   - 本层任何一处 panic 都被兜住并放行（I2）；连续 panic 会让整层自行熄火，等配置重新加载才恢复。
//
// 状态只在内存里，重启清零；条目数有上限（配置里的 max_sources），超了先清不活跃的（I8）。

import (
	"errors"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// sourceFailHalfLife 是分数的半衰期。
	sourceFailHalfLife = 10 * time.Minute
	// 级别阈值（衰减后的分数）。
	sourceWatchScore   = 5.0
	sourceDegradeFails = 30.0
	sourceTarpitScore  = 100.0
	// sourceIdleFails 是条目可以删掉的分数下限：低于它说明至少过了几个半衰期还没有新的信号。
	// 不能取 1：一次失败后分数略有衰减就会小于 1，逐个来的探测永远累计不起来。
	sourceIdleFails = 0.5
	// sourceMinDwell 是级别的最短停留时间：来源在某级别被敌意信号确认后，这段时间内级别不下降。
	// 分数刚好在阈值附近时，只靠衰减会让级别在两个值之间来回跳（监控与限流随之抖动）。
	sourceMinDwell = 2 * time.Minute
	// sourceGoodTTL 是认证成功记录的有效期。
	sourceGoodTTL = 7 * 24 * time.Hour

	// 同一来源同时在握手的连接数上限。
	sourceHandshakeMax         = 128
	sourceHandshakeMaxDegraded = 4

	// 同一来源同时占着的回落会话数上限。
	sourceFallbackMax         = 32
	sourceFallbackMaxDegraded = 2
	// 降级来源的回落令牌桶：每秒补一个，桶深 4。
	sourceFallbackRate  = 1.0
	sourceFallbackBurst = 4.0

	// 多入站失败：窗口内对 3 个以上不同入站失败算 multi_port。
	sourceMultiPortWindow = time.Minute
	sourceMultiPortTags   = 3

	sourceGuardShards     = 16
	sourceGuardMaxEntries = 1 << 16
	// sourceLogEvery 是级别变化日志的全局最小间隔，避免扫描高峰时刷屏。
	sourceLogEvery = 10 * time.Second
	// sourcePanicTrip 是累计兜住多少次 panic 后整层熄火。
	sourcePanicTrip = 10
)

// errSourceThrottled 是握手并发超限时返回给调用方的错误；调用方照常关连接。
var errSourceThrottled = errors.New("source throttled: too many concurrent handshakes")

// defaultSourceGuard 是进程级实例：同一台机器的所有入站共享，一个来源扫多个端口也算在一起。
var defaultSourceGuard = newSourceGuard(time.Now)

type sourceEntry struct {
	score    float64
	scoreAt  time.Time
	goodTill time.Time
	touched  time.Time
	hs, fb   int
	tp       int // 正在被拖延的连接数
	tokens   float64
	tokenAt  time.Time
	level    uint8 // 已记过日志的级别，用于只在变化时记一次
	peak     uint8 // 最近一次被敌意信号确认的级别，最短停留期内 levelOf 不低于它
	peakAt   time.Time
	tags     [sourceMultiPortTags]uint32
	tagN     uint8
	tagAt    time.Time
	multiHit time.Time
}

type sourceShard struct {
	mu      sync.Mutex
	entries map[netip.Addr]*sourceEntry
}

type sourceGuard struct {
	now    func() time.Time
	shards [sourceGuardShards]sourceShard

	throttledHandshakes atomic.Int64
	refusedFallbacks    atomic.Int64
	tarpitted           atomic.Int64
	degradedEvents      atomic.Int64
	// 「本来会处置」：monitor 状态下计数，不动连接。
	wouldDegrade atomic.Int64
	wouldTarpit  atomic.Int64
	udpObserved  atomic.Int64

	tarpitTotal atomic.Int64
	panics      atomic.Int64
	tripped     atomic.Bool
	lastLog     atomic.Int64 // unix nano
	agg         defenseAgg   // 上报窗口聚合（defense_report.go）

	// faultHook 只给测试：在每个对外方法开头调用，用来注入 panic。
	faultHook func()
}

func newSourceGuard(now func() time.Time) *sourceGuard {
	g := &sourceGuard{now: now}
	for i := range g.shards {
		g.shards[i].entries = make(map[netip.Addr]*sourceEntry)
	}
	return g
}

// active 判断防御层此刻是否在工作：总开关为 off 或已熄火都当作没有防御层（I2、I5）。
func (g *sourceGuard) active(cfg *DefenseConfig) bool {
	return cfg.Master != DefenseOff && !g.tripped.Load()
}

// onPanic 是各对外方法 recover 之后的统一处理：计数、记一次日志，累计过多就整层熄火。
func (g *sourceGuard) onPanic(r any) {
	n := g.panics.Add(1)
	if n == 1 || n == sourcePanicTrip {
		slog.Error("防御层内部 panic，已放行该连接", "panic", r, "累计", n)
	}
	if n >= sourcePanicTrip && g.tripped.CompareAndSwap(false, true) {
		slog.Error("防御层累计 panic 过多，整层熄火，连接路径恢复成没有防御层；重新加载配置文件后恢复")
	}
}

func (g *sourceGuard) shard(key netip.Addr) *sourceShard {
	b := key.As16()
	var h uint32 = 2166136261
	for _, c := range b {
		h ^= uint32(c)
		h *= 16777619
	}
	return &g.shards[h%sourceGuardShards]
}

// get 取（必要时建）条目并按时间衰减分数。调用方持锁。
func (s *sourceShard) get(key netip.Addr, now time.Time, maxEntries int) *sourceEntry {
	e := s.entries[key]
	if e == nil {
		if len(s.entries) >= maxEntries/sourceGuardShards {
			s.evict(now, maxEntries/sourceGuardShards)
		}
		e = &sourceEntry{tokens: sourceFallbackBurst, tokenAt: now}
		s.entries[key] = e
	}
	if e.score > 0 {
		if dt := now.Sub(e.scoreAt); dt > 0 {
			e.score *= math.Exp2(-float64(dt) / float64(sourceFailHalfLife))
			e.scoreAt = now
		}
		if e.score < 0.01 {
			e.score = 0
		}
	}
	e.touched = now
	return e
}

func (e *sourceEntry) good(now time.Time) bool { return e.goodTill.After(now) }

// levelOf 返回来源当前的级别（0..3）。认证成功过的来源恒为 0。
func (e *sourceEntry) levelOf(now time.Time) uint8 {
	if e.good(now) {
		return 0
	}
	var lvl uint8
	switch {
	case e.score >= sourceTarpitScore:
		lvl = 3
	case e.score >= sourceDegradeFails:
		lvl = 2
	case e.score >= sourceWatchScore:
		lvl = 1
	}
	if lvl < e.peak && now.Sub(e.peakAt) < sourceMinDwell {
		lvl = e.peak
	}
	return lvl
}

// idle 表示条目没有任何需要保留的状态，可以删。
func (e *sourceEntry) idle(now time.Time) bool {
	return !e.busy() && !e.good(now) && e.score < sourceIdleFails
}

func (e *sourceEntry) busy() bool { return e.hs != 0 || e.fb != 0 || e.tp != 0 }

// evict 在分片满时腾位置：先删不活跃的，还满就删不活跃里的任意一批；有在途连接的永远不删。
func (s *sourceShard) evict(now time.Time, limit int) {
	for k, e := range s.entries {
		if !e.busy() && (e.idle(now) || now.Sub(e.touched) > sourceFailHalfLife) {
			delete(s.entries, k)
		}
	}
	for k, e := range s.entries {
		if len(s.entries) < limit*3/4 {
			break
		}
		if !e.busy() {
			delete(s.entries, k)
		}
	}
}

// drop 在条目没有状态时立即删掉，正常流量因此不会在表里留下任何东西。
func (s *sourceShard) drop(key netip.Addr, e *sourceEntry, now time.Time) {
	if e.idle(now) {
		delete(s.entries, key)
	}
}

// 名额种类。
const (
	slotNone uint8 = iota
	slotHandshake
	slotFallback
	slotTarpit
)

// guardSlot 是一次占用的凭据，放在调用方栈上（不分配）。release 幂等，零值什么也不做。
type guardSlot struct {
	g    *sourceGuard
	s    *sourceShard
	e    *sourceEntry
	key  netip.Addr
	kind uint8
}

// release 归还名额。重复调用与零值调用都是空操作。
func (sl *guardSlot) release() {
	if sl == nil || sl.kind == slotNone {
		return
	}
	kind := sl.kind
	sl.kind = slotNone
	defer func() {
		if r := recover(); r != nil {
			sl.g.onPanic(r)
		}
	}()
	t := sl.g.now()
	sl.s.mu.Lock()
	switch kind {
	case slotHandshake:
		if sl.e.hs > 0 {
			sl.e.hs--
		}
	case slotFallback:
		if sl.e.fb > 0 {
			sl.e.fb--
		}
	case slotTarpit:
		if sl.e.tp > 0 {
			sl.e.tp--
		}
		sl.g.tarpitTotal.Add(-1)
	}
	sl.s.drop(sl.key, sl.e, t)
	sl.s.mu.Unlock()
}

// markGood 记一次认证成功。ip 是原始地址串（不带端口）。
func (g *sourceGuard) markGood(ip string) {
	defer func() {
		if r := recover(); r != nil {
			g.onPanic(r)
		}
	}()
	cfg := CurrentDefenseConfig()
	if !g.active(cfg) {
		return
	}
	if g.faultHook != nil {
		g.faultHook()
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return
	}
	key := normalizeKey(addr)
	now := g.now()
	s := g.shard(key)
	s.mu.Lock()
	e := s.get(key, now, cfg.MaxSources)
	e.goodTill = now.Add(sourceGoodTTL)
	s.mu.Unlock()
}

// acquireHandshake 登记一条开始握手的连接。超限返回 false，调用方关连接。
// slot 在握手结束（成败都要）时 release 一次；返回 false 时 slot 保持零值。
func (g *sourceGuard) acquireHandshake(addr net.Addr, slot *guardSlot) (ok bool) {
	ok = true
	defer func() {
		if r := recover(); r != nil {
			g.onPanic(r)
			*slot, ok = guardSlot{}, true
		}
	}()
	cfg := CurrentDefenseConfig()
	if !g.active(cfg) {
		return true
	}
	if g.faultHook != nil {
		g.faultHook()
	}
	key, udp, valid := addrKey(addr)
	if !valid || udp {
		return true
	}
	now := g.now()
	s := g.shard(key)
	s.mu.Lock()
	e := s.get(key, now, cfg.MaxSources)
	if !e.good(now) {
		limit := sourceHandshakeMax
		if e.levelOf(now) >= 2 {
			switch cfg.effective(LevelL2) {
			case DefenseEnforce:
				limit = sourceHandshakeMaxDegraded
			case DefenseMonitor:
				if e.hs >= sourceHandshakeMaxDegraded {
					g.wouldDegrade.Add(1)
				}
			}
		}
		if e.hs >= limit {
			s.drop(key, e, now)
			s.mu.Unlock()
			g.throttledHandshakes.Add(1)
			return false
		}
	}
	e.hs++
	s.mu.Unlock()
	*slot = guardSlot{g: g, s: s, e: e, key: key, kind: slotHandshake}
	return true
}

// tarpit 在来源处于 L3 且 L3 为 enforce 时占一个拖延名额并返回要等多久；否则返回 0。
// 名额有每来源与全局两道上限，满了就返回 0（退回 L2 的行为）。认证成功过的来源永远返回 0（I1）。
// 调用方等完后 release 返回的 slot。monitor 状态只计数。
func (g *sourceGuard) tarpit(addr net.Addr, slot *guardSlot) (delay time.Duration) {
	defer func() {
		if r := recover(); r != nil {
			g.onPanic(r)
			*slot, delay = guardSlot{}, 0
		}
	}()
	cfg := CurrentDefenseConfig()
	if !g.active(cfg) {
		return 0
	}
	mode := cfg.effective(LevelL3)
	if mode == DefenseOff {
		return 0
	}
	if g.faultHook != nil {
		g.faultHook()
	}
	key, udp, valid := addrKey(addr)
	if !valid || udp {
		return 0
	}
	now := g.now()
	s := g.shard(key)
	s.mu.Lock()
	e := s.get(key, now, cfg.MaxSources)
	if e.good(now) || e.levelOf(now) < 3 {
		s.drop(key, e, now)
		s.mu.Unlock()
		return 0
	}
	if mode == DefenseMonitor {
		s.mu.Unlock()
		g.wouldTarpit.Add(1)
		return 0
	}
	if e.tp >= cfg.MaxTarpitPer || g.tarpitTotal.Load() >= int64(cfg.MaxTarpitTotal) {
		s.mu.Unlock()
		return 0
	}
	e.tp++
	g.tarpitTotal.Add(1)
	s.mu.Unlock()
	g.tarpitted.Add(1)
	*slot = guardSlot{g: g, s: s, e: e, key: key, kind: slotTarpit}
	return cfg.TarpitDelay
}

// signal 记一条敌意信号。tag 是入站标签，用来数「碰了几个不同入站」。
func (g *sourceGuard) signal(addr net.Addr, sc Scenario, tag string) {
	g.signalEx(addr, sc, tag, signalExtra{})
}

// signalEx 同 signal，另带子原因与凭据哈希（只进上报桶）。
func (g *sourceGuard) signalEx(addr net.Addr, sc Scenario, tag string, x signalExtra) {
	defer func() {
		if r := recover(); r != nil {
			g.onPanic(r)
		}
	}()
	cfg := CurrentDefenseConfig()
	if !g.active(cfg) || sc == ScenarioNone || sc >= numScenarios {
		return
	}
	if g.faultHook != nil {
		g.faultHook()
	}
	key, udp, valid := addrKey(addr)
	if !valid {
		return
	}
	// 场景计数在这条信号的分数与上报窗口都落下之后才加：测试拿它当「信号已处理完」的栅栏，
	// 先加会让等到计数的一方读到半条信号（窗口里少一条，TestSignalCountPublishedAfterEffects）。
	defer scenarioCounts[sc].Add(1)
	if p, ok := cfg.infrastructurePrefix(key); ok {
		// 基础设施来源（中转入口、探针）：不计分、不进来源表，按网段折成一桶只供面板看。
		// 入口背后的扫描不能让入口被限，也不该逐来源刷屏——真实客户端靠 PROXY protocol 分开（accept_proxyproto.go）。
		g.agg.record(p.Addr(), sc, tag, g.now(), 0, false, udp, 0, x, true)
		return
	}
	if udp {
		g.udpObserved.Add(1)
		g.agg.record(key, sc, tag, g.now(), 0, false, true, 0, x, false)
		return
	}
	now := g.now()
	s := g.shard(key)
	s.mu.Lock()
	multiFired := false
	e := s.get(key, now, cfg.MaxSources)
	e.score += scenarioWeights[sc]
	e.scoreAt = now
	if tag != "" {
		h := tagHash(tag)
		if now.Sub(e.tagAt) > sourceMultiPortWindow {
			e.tagN, e.tagAt = 0, now
		}
		seen := false
		for i := uint8(0); i < e.tagN; i++ {
			seen = seen || e.tags[i] == h
		}
		if !seen && e.tagN < sourceMultiPortTags {
			e.tags[e.tagN] = h
			e.tagN++
			if e.tagN >= sourceMultiPortTags && now.Sub(e.multiHit) > sourceMultiPortWindow {
				e.multiHit = now
				e.score += scenarioWeights[ScenarioMultiPort]
				multiFired = true
			}
		}
	}
	lvl := e.levelOf(now)
	if lvl >= e.peak || now.Sub(e.peakAt) >= sourceMinDwell {
		e.peak, e.peakAt = lvl, now
	}
	changed := lvl != e.level
	e.level = lvl
	authenticated := e.good(now)
	s.mu.Unlock()
	g.agg.record(key, sc, tag, now, lvl, authenticated, false, addrPort(addr), x, false)
	if multiFired {
		// 同一条连接触发的合成信号，端口已在上一行采样过，不重复算。
		g.agg.record(key, ScenarioMultiPort, "", now, lvl, authenticated, false, 0, signalExtra{}, false)
		scenarioCounts[ScenarioMultiPort].Add(1)
	}
	if changed && lvl >= 2 {
		g.degradedEvents.Add(1)
		g.logLevel(key, lvl, cfg)
	}
}

func (g *sourceGuard) logLevel(key netip.Addr, lvl uint8, cfg *DefenseConfig) {
	nowNano := g.now().UnixNano()
	last := g.lastLog.Load()
	if nowNano-last < int64(sourceLogEvery) || !g.lastLog.CompareAndSwap(last, nowNano) {
		return
	}
	mode := cfg.effective(int(lvl))
	slog.Info("来源升级（只限制未认证连接，已认证连接不受影响）",
		"source", key.String(), "级别", lvl, "状态", mode.String(),
		"累计握手限流", g.throttledHandshakes.Load(),
		"累计回落拒绝", g.refusedFallbacks.Load(),
		"累计拖延", g.tarpitted.Load(),
		"累计升级来源", g.degradedEvents.Load())
}

// acquireFallback 登记一条要占回落名额的连接。超限返回 false，调用方直接关连接
// （与全进程名额用尽时的原做法一致）。
func (g *sourceGuard) acquireFallback(addr net.Addr, slot *guardSlot) (ok bool) {
	ok = true
	defer func() {
		if r := recover(); r != nil {
			g.onPanic(r)
			*slot, ok = guardSlot{}, true
		}
	}()
	cfg := CurrentDefenseConfig()
	if !g.active(cfg) {
		return true
	}
	if g.faultHook != nil {
		g.faultHook()
	}
	key, udp, valid := addrKey(addr)
	if !valid || udp {
		return true
	}
	now := g.now()
	s := g.shard(key)
	s.mu.Lock()
	e := s.get(key, now, cfg.MaxSources)
	if !e.good(now) {
		limit := sourceFallbackMax
		degraded := e.levelOf(now) >= 2
		mode := cfg.effective(LevelL2)
		enforce := degraded && mode == DefenseEnforce
		if enforce {
			limit = sourceFallbackMaxDegraded
		}
		if e.fb >= limit {
			s.drop(key, e, now)
			s.mu.Unlock()
			g.refusedFallbacks.Add(1)
			return false
		}
		if degraded && mode == DefenseMonitor && e.fb >= sourceFallbackMaxDegraded {
			g.wouldDegrade.Add(1)
		}
		if enforce {
			e.tokens = math.Min(sourceFallbackBurst, e.tokens+sourceFallbackRate*now.Sub(e.tokenAt).Seconds())
			e.tokenAt = now
			if e.tokens < 1 {
				s.drop(key, e, now)
				s.mu.Unlock()
				g.refusedFallbacks.Add(1)
				return false
			}
			e.tokens--
		}
	}
	e.fb++
	s.mu.Unlock()
	*slot = guardSlot{g: g, s: s, e: e, key: key, kind: slotFallback}
	return true
}
