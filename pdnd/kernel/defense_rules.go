package kernel

// 面板下发的防御规则（L4 临时丢弃 / L5 长期封禁）的节点侧：收包验签、断路器、原子换表，以及 accept 之后的丢弃。
// 线格式、签名、匹配表与断路器的实现在 nodeapi/defrules；设计与不变量见 docs/node-defense/DESIGN.md I1–I4、I6、I10、I11。
//
// 这一层只做三件事，且任何一件出问题都退化成「没有这条规则」，不会让节点掉线（I2）：
//   - 接收：用第一次收到时钉住的面板公钥验签，解码，过断路器（会命中太多近期认证成功的来源就整包拒收），通过才换表；
//   - 查询：accept 之后、握手之前，来源命中没过期的规则且不在 never-block 里，按该级的开关处置（enforce 关连接，monitor 只计数，off 不管）；
//   - never-block：认证成功过的来源、本机与内网地址、本机配置 never_block 里的网段，永远不被丢弃（I1、I11）。
// UDP 来源不经过这里：accept 循环只管 TCP（I10）。

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"github.com/aegispanel/nodeagent/kernel/base"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aegispanel/nodeapi/defrules"

	"github.com/aegispanel/nodeagent/core"
)

// panelRules 是一个面板（consumer）的规则状态。
type panelRules struct {
	table *defrules.Table
	pub   ed25519.PublicKey
}

var (
	ruleMu sync.Mutex
	// panelRuleSets 的写入由 ruleMu 保护；热路径读 activeRuleTables 这份只读快照。
	panelRuleSets    = map[string]*panelRules{}
	activeRuleTables atomic.Pointer[[]*defrules.Table]

	ruleDrops        atomic.Uint64
	wouldRuleDrop    atomic.Uint64
	rulesRejected    atomic.Uint64
	ruleBreakerTrips atomic.Uint64
)

// 规则相关错误。
var (
	errRulesNoKey      = errors.New("rules: 还没钉住面板的签名公钥，且这次也没带")
	errRulesKeyChanged = errors.New("rules: 面板的签名公钥与已钉住的不一致")
	errRulesKeyID      = errors.New("rules: key_id 与公钥对不上")
)

// publishRuleTablesLocked 重建热路径读的快照。调用方持有 ruleMu。
func publishRuleTablesLocked() {
	tabs := make([]*defrules.Table, 0, len(panelRuleSets))
	for _, p := range panelRuleSets {
		tabs = append(tabs, p.table)
	}
	activeRuleTables.Store(&tabs)
}

// ApplyPanelRules 实现 core.DefenseRuleController：验签、解码、过断路器、换表。任何失败旧表原样保留并计入被拒收。
// 公钥在第一次收到时钉住（之后只认这把，不一致就拒绝）；bundle 为空表示只同步公钥。
func (c *NativeCore) ApplyPanelRules(consumer string, r core.PanelDefenseRules) (core.RulesResult, error) {
	res, err := applyPanelRules(consumer, r, time.Now())
	if err != nil && !errors.Is(err, defrules.ErrStale) {
		rulesRejected.Add(1)
		var be *defrules.BreakerError
		if errors.As(err, &be) {
			ruleBreakerTrips.Add(1)
		}
	}
	return res, err
}

var _ core.DefenseRuleController = (*NativeCore)(nil)

func applyPanelRules(consumer string, r core.PanelDefenseRules, now time.Time) (core.RulesResult, error) {
	ruleMu.Lock()
	defer ruleMu.Unlock()
	p := panelRuleSets[consumer]
	if len(r.PublicKey) != 0 {
		if len(r.PublicKey) != ed25519.PublicKeySize {
			return core.RulesResult{}, fmt.Errorf("rules: 公钥长度 %d", len(r.PublicKey))
		}
		// 带公钥就必须带对得上的 key_id：不带不能当成跳过检查
		if r.KeyID != defrules.KeyID(r.PublicKey) {
			return core.RulesResult{}, errRulesKeyID
		}
		if p != nil && p.pub != nil && !p.pub.Equal(ed25519.PublicKey(r.PublicKey)) {
			return core.RulesResult{}, errRulesKeyChanged
		}
	}
	if p == nil || p.pub == nil {
		if len(r.PublicKey) == 0 {
			return core.RulesResult{}, errRulesNoKey
		}
		if p == nil {
			p = &panelRules{table: defrules.NewTable()}
		}
		p.pub = append(ed25519.PublicKey(nil), r.PublicKey...)
		panelRuleSets[consumer] = p
		publishRuleTablesLocked()
	}
	if len(r.Bundle) == 0 {
		return core.RulesResult{Seq: p.table.Seq(), Rules: p.table.Current().Len()}, nil
	}
	if err := defrules.Verify(p.pub, r.Bundle, r.Signature); err != nil {
		return core.RulesResult{}, err
	}
	b, err := defrules.Decode(r.Bundle)
	if err != nil {
		return core.RulesResult{}, err
	}
	res, err := p.table.Apply(b, now, defrules.AuthBreaker{Sources: goodSourceList})
	if err != nil {
		return core.RulesResult{}, err
	}
	return core.RulesResult{Seq: res.Seq, Rules: res.Rules, Added: res.Added, Removed: res.Removed}, nil
}

// ruleStats 给上报用：consumer 已应用的 seq、所有面板合计的有效规则数，以及进程级计数。
func ruleStats(consumer string) (seq uint64, active uint32) {
	ruleMu.Lock()
	defer ruleMu.Unlock()
	if p := panelRuleSets[consumer]; p != nil {
		seq = p.table.Seq()
	}
	n := 0
	for _, p := range panelRuleSets {
		n += p.table.Current().Len()
	}
	return seq, uint32(n)
}

// goodSourceList 是断路器的依据：当前认证成功过的来源（IPv6 为 /64 前缀地址）。
func goodSourceList() []netip.Addr { return defaultSourceGuard.goodSources() }

// goodSources 列出认证成功记录还有效的来源。
func (g *sourceGuard) goodSources() []netip.Addr {
	now := g.now()
	var out []netip.Addr
	for i := range g.shards {
		s := &g.shards[i]
		s.mu.Lock()
		for k, e := range s.entries {
			if e.good(now) {
				out = append(out, k)
			}
		}
		s.mu.Unlock()
	}
	return out
}

// isGood 报告来源是否认证成功过（记录有效期内）。
func (g *sourceGuard) isGood(a netip.Addr) bool {
	key := normalizeKey(a)
	s := g.shard(key)
	now := g.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[key]
	return e != nil && e.good(now)
}

// neverBlocked 判断来源是否永远不丢弃：本机、内网、链路本地、未指定，以及本机配置 never_block 里的网段。
// 认证成功过的另算（需要查来源守卫）。
func neverBlocked(a netip.Addr, cfg *DefenseConfig) bool {
	a = a.Unmap()
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsUnspecified() || a.IsMulticast() || a.IsInterfaceLocalMulticast() {
		return true
	}
	for _, p := range cfg.NeverBlock {
		if p.Contains(a) {
			return true
		}
	}
	// 基础设施网段（含 PROXY 可信前置）也永不丢：入口背后的扫描不能把入口本身封掉。
	if _, ok := cfg.infrastructurePrefix(a); ok {
		return true
	}
	return false
}

// denyBySourceRules 在 accept 之后、握手之前调用：命中且按该级开关要处置时返回 true，调用方立即关连接。
// 没有任何规则时只有一次原子读；任何 panic 都当作未命中（I2）。
func denyBySourceRules(conn net.Conn) (deny bool) {
	tabs := activeRuleTables.Load()
	if tabs == nil || len(*tabs) == 0 {
		return false
	}
	defer func() {
		if r := recover(); r != nil {
			defaultSourceGuard.onPanic(r)
			deny = false
		}
	}()
	addr, ok := base.RemoteAddr(conn)
	if !ok {
		return false
	}
	now := time.Now()
	cfg := CurrentDefenseConfig()
	if denyByRuleTables(addr, *tabs, cfg, now) {
		return true
	}
	greylistBySourceRules(addr, *tabs, cfg, now)
	return false
}

func denyByRuleTables(addr netip.Addr, tabs []*defrules.Table, cfg *DefenseConfig, now time.Time) bool {
	var best defrules.Match
	var hit bool
	for _, t := range tabs {
		if m, ok := t.Current().Lookup(addr, now); ok && (!hit || ruleOutranks(m, best)) {
			best, hit = m, true
		}
	}
	if !hit {
		return false
	}
	mode := cfg.effective(int(best.Level))
	if mode == DefenseOff {
		return false
	}
	if mode == DefenseEnforce && best.Reason&defrules.ReasonObserve != 0 {
		mode = DefenseMonitor
	}
	if neverBlocked(addr, cfg) || defaultSourceGuard.isGood(addr) {
		return false
	}
	if mode == DefenseMonitor {
		wouldRuleDrop.Add(1)
		return false
	}
	ruleDrops.Add(1)
	logRuleDrop(best)
	return true
}

// ruleOutranks 在两个面板的规则同时命中同一来源时决定听谁的：级别高的优先；同级时会真正处置的压过只观察的。
func ruleOutranks(a, b defrules.Match) bool {
	if a.Level != b.Level {
		return a.Level > b.Level
	}
	return b.Reason&defrules.ReasonObserve != 0 && a.Reason&defrules.ReasonObserve == 0
}

var lastRuleDropLog atomic.Int64

// logRuleDrop 限频记一条日志（只有规则 id，不带来源地址）。
func logRuleDrop(m defrules.Match) {
	now := time.Now().UnixNano()
	last := lastRuleDropLog.Load()
	if now-last < int64(sourceLogEvery) || !lastRuleDropLog.CompareAndSwap(last, now) {
		return
	}
	slog.Info("按面板规则丢弃来源连接", "rule", m.ID, "level", m.Level, "累计", ruleDrops.Load())
}
