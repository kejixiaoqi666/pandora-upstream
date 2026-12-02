package kernel

// 灰名单（外部情报，DEF-602）的节点侧。面板把公开扫描器 / 滥用名单和 CrowdSec 拦截器的决定编进规则包里的 Grey 规则
// （L2 或 L3），节点在 accept 之后查一次：命中的来源把它在来源守卫里的分数抬到该级的门槛，之后的限制全部走已有的
// L2 / L3 逻辑（只限制未认证连接、认证成功过的来源免限、半衰期自然回落、各级开关 off / monitor / enforce）。
//
// 灰名单永远不丢弃连接：这里不返回 deny，也不写进内核层的丢弃集合（defrules.Table.Entries 只给丢弃规则）。
// 带 ReasonObserve 的规则（面板灰名单策略在 monitor 时下发）只计数「本来会降级」，不改分数。

import (
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeapi/defrules"
)

var (
	greyApplied atomic.Uint64
	wouldGrey   atomic.Uint64
)

func greylistBySourceRules(addr netip.Addr, tabs []*defrules.Table, cfg *DefenseConfig, now time.Time) {
	var best defrules.Match
	var hit bool
	for _, t := range tabs {
		if m, ok := t.Grey().Lookup(addr, now); ok && (!hit || ruleOutranks(m, best)) {
			best, hit = m, true
		}
	}
	if !hit || !defaultSourceGuard.active(cfg) {
		return
	}
	if cfg.effective(int(best.Level)) == DefenseOff || neverBlocked(addr, cfg) {
		return
	}
	if best.Reason&defrules.ReasonObserve != 0 {
		wouldGrey.Add(1)
		return
	}
	if defaultSourceGuard.seedFloor(addr, best.Level) {
		greyApplied.Add(1)
	}
}

// seedFloor 把来源的分数抬到 level 对应的门槛（只抬不降，不累加：同一来源反复连接不会越抬越高）。
// 认证成功过的来源不动（它们本来就免限）。返回是否真的改了分数。
func (g *sourceGuard) seedFloor(addr netip.Addr, level uint8) (changed bool) {
	defer func() {
		if r := recover(); r != nil {
			g.onPanic(r)
			changed = false
		}
	}()
	var floor float64
	switch level {
	case defrules.LevelDegrade:
		floor = sourceDegradeFails
	case defrules.LevelTarpit:
		floor = sourceTarpitScore
	default:
		return false
	}
	cfg := CurrentDefenseConfig()
	if g.faultHook != nil {
		g.faultHook()
	}
	key := normalizeKey(addr)
	now := g.now()
	s := g.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.get(key, now, cfg.MaxSources)
	if e.good(now) || e.score >= floor {
		return false
	}
	e.score, e.scoreAt = floor, now
	lvl := e.levelOf(now)
	if lvl >= e.peak || now.Sub(e.peakAt) >= sourceMinDwell {
		e.peak, e.peakAt = lvl, now
	}
	return true
}
