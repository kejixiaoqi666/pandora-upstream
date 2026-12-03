package kernel

import (
	"net/netip"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeagent/core"
)

// 上报用的窗口聚合（DESIGN 第 4 节，I8 资源有界、I9 隐私最小化）。
//
// 引擎每记一条信号，就按 (来源键, 场景, 入站标签) 累加进每个已登记取数方（面板）的窗口；取数方周期性
// DrainDefenseWindow 取走并开始下一个窗口。每个窗口的桶数有上限，满了新的桶被丢弃并计数，已有的桶照常累加；
// 取数方数量也有上限。没有取数方登记时记录是一次原子读，什么都不做。

const (
	// defenseMaxBuckets 是单个取数方窗口里桶数的上限（每桶约 170 字节，含 32 个凭据哈希，约 700KB）。
	defenseMaxBuckets = 4096
	// defenseMaxConsumers 是同时登记的取数方上限（一个进程接几个面板）。
	defenseMaxConsumers = 16
)

type bucketKey struct {
	src    netip.Addr
	sc     Scenario
	tag    string
	detail uint8
}

// credSetMax 是一个桶里记的不同凭据哈希上限：够分开「一个凭据反复试」与「换着凭据爆破」，再多也只是「很多」。
const credSetMax = 32

// credSet 是窗口内见过的不同凭据哈希（有界、线性查找：桶里通常只有一两个）。
type credSet struct {
	n uint8
	h [credSetMax]uint16
}

func (s *credSet) add(h uint16) {
	for i := uint8(0); i < s.n; i++ {
		if s.h[i] == h {
			return
		}
	}
	if s.n < credSetMax {
		s.h[s.n] = h
		s.n++
	}
}

type bucketVal struct {
	count          uint32
	first, last    time.Time
	level          uint8
	authenticated  bool
	observeOnly    bool
	infrastructure bool
	ports          portTrack
	creds          credSet
}

type consumerWindow struct {
	start   time.Time
	buckets map[bucketKey]*bucketVal
	dropped uint64
}

type defenseAgg struct {
	n         atomic.Int32 // 已登记的取数方数，0 时 record 直接返回
	mu        sync.Mutex
	consumers map[string]*consumerWindow
}

func (a *defenseAgg) record(key netip.Addr, sc Scenario, tag string, now time.Time, level uint8, authenticated, observeOnly bool, port uint16, x signalExtra, infrastructure bool) {
	if a.n.Load() == 0 {
		return
	}
	bk := bucketKey{src: key, sc: sc, tag: tag, detail: x.detail}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, w := range a.consumers {
		b := w.buckets[bk]
		if b == nil {
			if len(w.buckets) >= defenseMaxBuckets {
				w.dropped++
				continue
			}
			b = &bucketVal{first: now, infrastructure: infrastructure}
			w.buckets[bk] = b
		}
		if b.count < ^uint32(0) {
			b.count++
		}
		b.last = now
		if level > b.level {
			b.level = level
		}
		b.authenticated = b.authenticated || authenticated
		b.observeOnly = observeOnly
		b.ports.observe(port)
		if x.hasCred {
			b.creds.add(x.cred)
		}
	}
}

// drain 取走 consumer 的窗口。第一次出现的 consumer 只登记，返回空窗口（从此刻开始记）。
func (a *defenseAgg) drain(consumer string, now time.Time) (core.DefenseWindow, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.consumers[consumer]
	if w == nil {
		if len(a.consumers) >= defenseMaxConsumers {
			return core.DefenseWindow{Start: now, End: now}, false
		}
		if a.consumers == nil {
			a.consumers = make(map[string]*consumerWindow)
		}
		a.consumers[consumer] = &consumerWindow{start: now, buckets: make(map[bucketKey]*bucketVal)}
		a.n.Store(int32(len(a.consumers)))
		return core.DefenseWindow{Start: now, End: now}, true
	}
	out := core.DefenseWindow{Start: w.start, End: now, Dropped: w.dropped}
	out.Buckets = make([]core.DefenseBucket, 0, len(w.buckets))
	for k, v := range w.buckets {
		out.Buckets = append(out.Buckets, core.DefenseBucket{
			Source: k.src.String(), Scenario: uint8(k.sc), Count: v.count,
			First: v.first, Last: v.last, Inbound: k.tag,
			Level: v.level, Authenticated: v.authenticated, ObserveOnly: v.observeOnly,
			PortPairs: v.ports.pairs, PortSame: v.ports.same, PortSeq: v.ports.seq,
			Detail: k.detail, DistinctCredentials: v.creds.n, Infrastructure: v.infrastructure,
		})
	}
	sort.Slice(out.Buckets, func(i, j int) bool {
		x, y := out.Buckets[i], out.Buckets[j]
		if x.Count != y.Count {
			return x.Count > y.Count
		}
		if x.Source != y.Source {
			return x.Source < y.Source
		}
		if x.Scenario != y.Scenario {
			return x.Scenario < y.Scenario
		}
		if x.Inbound != y.Inbound {
			return x.Inbound < y.Inbound
		}
		return x.Detail < y.Detail
	})
	w.start, w.buckets, w.dropped = now, make(map[bucketKey]*bucketVal), 0
	return out, true
}

// stats 汇总累计计数与当前状态；consumer 是取数方（面板），用来带出它已应用的设置修订号。
func (g *sourceGuard) stats(consumer string) core.DefenseStats {
	tracked := 0
	for i := range g.shards {
		s := &g.shards[i]
		s.mu.Lock()
		tracked += len(s.entries)
		s.mu.Unlock()
	}
	cfg := CurrentDefenseConfig()
	ruleSeq, ruleActive := ruleStats(consumer)
	return core.DefenseStats{
		ThrottledHandshakes: uint64(g.throttledHandshakes.Load()),
		RefusedFallbacks:    uint64(g.refusedFallbacks.Load()),
		Tarpitted:           uint64(g.tarpitted.Load()),
		UDPObserved:         uint64(g.udpObserved.Load()),
		WouldDegrade:        uint64(g.wouldDegrade.Load()),
		WouldTarpit:         uint64(g.wouldTarpit.Load()),
		DegradedEvents:      uint64(g.degradedEvents.Load()),
		TrackedSources:      uint32(tracked),
		Mode:                cfg.Master.String(),
		Panics:              uint64(g.panics.Load()),
		Tripped:             g.tripped.Load(),

		EffectiveLevels:         effectiveLevelsString(cfg),
		AppliedSettingsRevision: panelDefenseRevision(consumer),

		AppliedRulesSeq: ruleSeq,
		RulesActive:     ruleActive,
		RulesRejected:   rulesRejected.Load(),
		BreakerTrips:    ruleBreakerTrips.Load(),
		RuleDrops:       ruleDrops.Load(),
		WouldRuleDrop:   wouldRuleDrop.Load(),
		GreyApplied:     greyApplied.Load(),
		WouldGrey:       wouldGrey.Load(),

		KernelFW:          FirewallStateNow(),
		KernelFWScanFlags: fwScanFlagged.Load(),
	}
}

// DrainDefenseWindow 实现 core.DefenseReporter。
func (g *sourceGuard) drainWindow(consumer string, now time.Time) core.DefenseWindow {
	w, _ := g.agg.drain(consumer, now)
	w.Stats = g.stats(consumer)
	return w
}

// DrainDefenseWindow 让 NativeCore 成为 core.DefenseReporter。
func (c *NativeCore) DrainDefenseWindow(consumer string, now time.Time) core.DefenseWindow {
	return defaultSourceGuard.drainWindow(consumer, now)
}

var _ core.DefenseReporter = (*NativeCore)(nil)

// ApplyPanelDefense 实现 core.DefenseController。
func (c *NativeCore) ApplyPanelDefense(consumer string, s core.PanelDefenseSettings) error {
	p, err := ParsePanelDefense(s.Revision, s.Mode, s.Level2, s.Level3, s.Level4, s.Level5)
	if err != nil {
		return err
	}
	SetPanelDefense(consumer, p)
	return nil
}

var _ core.DefenseController = (*NativeCore)(nil)
