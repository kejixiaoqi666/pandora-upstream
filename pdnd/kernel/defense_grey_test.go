package kernel

import (
	"net/netip"
	"testing"
	"time"

	"github.com/aegispanel/nodeapi/defrules"
)

func greyRule(id uint64, prefix string, level uint8) defrules.Rule {
	return defrules.Rule{Op: defrules.Grey, Level: level, Prefix: netip.MustParsePrefix(prefix), TTL: time.Hour, ID: id, Reason: 9}
}

func resetGrey(t *testing.T) {
	t.Helper()
	resetRules(t)
	greyApplied.Store(0)
	wouldGrey.Store(0)
	t.Cleanup(func() { greyApplied.Store(0); wouldGrey.Store(0) })
}

func applyRules(t *testing.T, consumer string, k rulesKit, b defrules.Bundle) {
	t.Helper()
	if _, err := (&NativeCore{}).ApplyPanelRules(consumer, k.pkg(t, b)); err != nil {
		t.Fatal(err)
	}
}

// scoreOf 持分片锁读分数：entryOf 返回的指针出了锁就会被入站 goroutine 改写。
func scoreOf(g *sourceGuard, ip string) float64 {
	k := keyOf(ip)
	s := g.shard(k)
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.entries[k]; e != nil {
		return e.score
	}
	return -1
}

// 灰名单命中：来源被抬到 L2 / L3 的门槛，连接本身永远不会被丢弃。
func TestGreylistRaisesLevelButNeverDrops(t *testing.T) {
	resetGrey(t)
	g, clk := newTestGuard(t)
	k := newRulesKit(t)
	applyRules(t, "p", k, snap(1, greyRule(1, "198.51.100.0/24", defrules.LevelDegrade), greyRule(2, "192.0.2.0/24", defrules.LevelTarpit),
		greyRule(3, "2001:db8:7::/48", defrules.LevelDegrade)))

	for _, c := range []struct {
		ip    string
		score float64
		level uint8
	}{
		{"198.51.100.9", sourceDegradeFails, 2},
		{"192.0.2.9", sourceTarpitScore, 3},
		{"2001:db8:7:1::5", sourceDegradeFails, 2},
	} {
		if denyBySourceRules(tcpConn(c.ip)) {
			t.Fatalf("%s：灰名单不能丢连接", c.ip)
		}
		e := entryOf(g, c.ip)
		if e == nil || e.score != c.score || e.levelOf(clk.now()) != c.level {
			t.Fatalf("%s：期望分数 %v 级别 %d，得 %+v", c.ip, c.score, c.level, e)
		}
	}
	// 没命中的来源不建条目
	if denyBySourceRules(tcpConn("203.0.113.1")) || entryOf(g, "203.0.113.1") != nil {
		t.Fatal("没命中灰名单的来源不该有条目")
	}
	if got := GreyStatsNow(); got.Applied != 3 || got.Observed != 0 {
		t.Fatalf("计数不对：%+v", got)
	}
}

// 反复连接不会越抬越高，也不会把已经更高的分数压下来；同一 /64 的其他地址共用一个条目。
func TestGreylistSeedsOnlyUpToTheFloor(t *testing.T) {
	resetGrey(t)
	g, clk := newTestGuard(t)
	k := newRulesKit(t)
	applyRules(t, "p", k, snap(1, greyRule(1, "198.51.100.0/24", defrules.LevelDegrade), greyRule(2, "192.0.2.0/24", defrules.LevelDegrade)))

	for i := 0; i < 50; i++ {
		denyBySourceRules(tcpConn("198.51.100.9"))
	}
	if got := scoreOf(g, "198.51.100.9"); got != sourceDegradeFails {
		t.Fatalf("反复连接后分数应停在门槛：%v", got)
	}
	if got := GreyStatsNow().Applied; got != 1 {
		t.Fatalf("门槛以上的重复命中不该再算改了分数：%d", got)
	}
	failN(g, "192.0.2.50", 60)
	before := scoreOf(g, "192.0.2.50")
	denyBySourceRules(tcpConn("192.0.2.50"))
	if got := scoreOf(g, "192.0.2.50"); got != before || before <= sourceDegradeFails {
		t.Fatalf("已经更高的分数不能被压低：%v → %v", before, got)
	}

	// 停止连接后按半衰期回落：灰名单不是封禁
	clk.advance(6 * sourceFailHalfLife)
	key := keyOf("198.51.100.9")
	sh := g.shard(key)
	sh.mu.Lock()
	lvl := sh.get(key, clk.now(), 1<<20).levelOf(clk.now()) // 分数在读取时才衰减
	sh.mu.Unlock()
	if lvl >= 2 {
		t.Fatalf("长时间不再连接后应回落到 L2 以下，得 L%d", lvl)
	}
}

// 认证成功过的来源、never-block 里的地址、该级开关为 off 时都不动；总开关关闭也不动。
func TestGreylistExemptions(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t, func(c *DefenseConfig) {
		c.NeverBlock = []netip.Prefix{netip.MustParsePrefix("198.51.100.200/32")}
		c.Levels[LevelL3] = DefenseOff
	})
	k := newRulesKit(t)
	applyRules(t, "p", k, snap(1, greyRule(1, "198.51.100.0/24", defrules.LevelDegrade), greyRule(2, "192.0.2.0/24", defrules.LevelTarpit)))

	g.markGood("198.51.100.77")
	denyBySourceRules(tcpConn("198.51.100.77"))
	if got := scoreOf(g, "198.51.100.77"); got > 0 {
		t.Fatalf("认证成功过的来源不该被抬分：%v", got)
	}
	denyBySourceRules(tcpConn("198.51.100.200"))
	if got := scoreOf(g, "198.51.100.200"); got != -1 {
		t.Fatalf("never-block 里的地址不该有条目：%v", got)
	}
	denyBySourceRules(tcpConn("192.0.2.5"))
	if got := scoreOf(g, "192.0.2.5"); got != -1 {
		t.Fatalf("L3 开关为 off 时不该抬到 L3：%v", got)
	}
	denyBySourceRules(tcpConn("198.51.100.5"))
	if got := scoreOf(g, "198.51.100.5"); got != sourceDegradeFails {
		t.Fatalf("L2 仍应生效：%v", got)
	}

	SetDefenseConfig(func() DefenseConfig { c := *CurrentDefenseConfig(); c.Master = DefenseOff; return c }())
	denyBySourceRules(tcpConn("198.51.100.6"))
	if got := scoreOf(g, "198.51.100.6"); got != -1 {
		t.Fatalf("总开关关闭时不该有任何动作：%v", got)
	}
}

// 熄火后（守卫自己出过 panic 被切断）不再改任何状态。
func TestGreylistSkipsWhenGuardTripped(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	k := newRulesKit(t)
	applyRules(t, "p", k, snap(1, greyRule(1, "198.51.100.0/24", defrules.LevelDegrade)))
	g.tripped.Store(true)
	denyBySourceRules(tcpConn("198.51.100.9"))
	if entryOf(g, "198.51.100.9") != nil {
		t.Fatal("守卫熄火后不该再建条目")
	}
}

// 只观察的灰名单规则（面板灰名单策略在 monitor）：只计数，不改分数。
func TestGreylistObserveOnly(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	k := newRulesKit(t)
	obs := greyRule(1, "198.51.100.0/24", defrules.LevelDegrade)
	obs.Reason = 9 | defrules.ReasonObserve
	applyRules(t, "p", k, snap(1, obs, greyRule(2, "192.0.2.0/24", defrules.LevelDegrade)))

	denyBySourceRules(tcpConn("198.51.100.9"))
	if got := scoreOf(g, "198.51.100.9"); got != -1 {
		t.Fatalf("只观察的规则不该改分数：%v", got)
	}
	if got := GreyStatsNow(); got.Observed != 1 || got.Applied != 0 {
		t.Fatalf("计数不对：%+v", got)
	}
	denyBySourceRules(tcpConn("192.0.2.9"))
	if got := scoreOf(g, "192.0.2.9"); got != sourceDegradeFails {
		t.Fatalf("同一包里的普通灰名单规则照常生效：%v", got)
	}
}

// 灰名单条目比丢弃规则前缀更长时，丢弃规则仍然生效，灰名单也不会抬分（连接已被丢）。
func TestGreylistDoesNotShieldOrBlendWithDeny(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t, func(c *DefenseConfig) { c.Levels[LevelL4] = DefenseEnforce })
	k := newRulesKit(t)
	applyRules(t, "p", k, snap(1, denyRule(1, "203.0.113.0/24", 4), greyRule(2, "203.0.113.64/26", defrules.LevelTarpit)))
	if !denyBySourceRules(tcpConn("203.0.113.70")) {
		t.Fatal("更长前缀的灰名单不能遮住丢弃规则")
	}
	if got := scoreOf(g, "203.0.113.70"); got != -1 {
		t.Fatalf("被丢弃的连接不该再抬分：%v", got)
	}
	// 丢弃规则只在观察 / 监视时放行，这时灰名单照常抬分
	SetDefenseConfig(func() DefenseConfig { c := *CurrentDefenseConfig(); c.Levels[LevelL4] = DefenseMonitor; return c }())
	if denyBySourceRules(tcpConn("203.0.113.70")) {
		t.Fatal("monitor 下不该丢")
	}
	if got := scoreOf(g, "203.0.113.70"); got != sourceTarpitScore {
		t.Fatalf("放行后灰名单应抬分：%v", got)
	}
}

// 两个面板都命中：级别高的赢；同级时真处置的压过只观察的。
func TestGreylistHighestLevelAcrossPanels(t *testing.T) {
	for i := 0; i < 40; i++ {
		resetGrey(t)
		g, _ := newTestGuard(t)
		k := newRulesKit(t)
		hi := greyRule(1, "198.51.100.0/24", defrules.LevelTarpit)
		hi.Reason |= defrules.ReasonObserve
		applyRules(t, "a", k, snap(1, hi))
		applyRules(t, "b", k, snap(1, greyRule(1, "198.51.100.0/24", defrules.LevelDegrade)))
		denyBySourceRules(tcpConn("198.51.100.9"))
		if got := scoreOf(g, "198.51.100.9"); got != -1 {
			t.Fatalf("L3 只观察压过 L2 真处置：不该改分数，得 %v", got)
		}
	}
	for i := 0; i < 40; i++ {
		resetGrey(t)
		g, _ := newTestGuard(t)
		k := newRulesKit(t)
		obs := greyRule(1, "198.51.100.0/24", defrules.LevelDegrade)
		obs.Reason |= defrules.ReasonObserve
		applyRules(t, "a", k, snap(1, obs))
		applyRules(t, "b", k, snap(1, greyRule(1, "198.51.100.0/24", defrules.LevelDegrade)))
		denyBySourceRules(tcpConn("198.51.100.9"))
		if got := scoreOf(g, "198.51.100.9"); got != sourceDegradeFails {
			t.Fatalf("同级时真处置的灰名单应压过只观察的：%v", got)
		}
	}
}

// 灰名单的实际效果：L2 来源的握手并发被限制，且不影响认证成功过的来源。
func TestGreylistDegradesHandshakeConcurrency(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	k := newRulesKit(t)
	applyRules(t, "p", k, snap(1, greyRule(1, "198.51.100.0/24", defrules.LevelDegrade)))
	denyBySourceRules(tcpConn("198.51.100.9"))
	var slots []guardSlot
	ok := 0
	for i := 0; i < sourceHandshakeMaxDegraded+3; i++ {
		var s guardSlot
		if g.acquireHandshake(tcpAddr("198.51.100.9"), &s) {
			ok++
			slots = append(slots, s)
		}
	}
	if ok != sourceHandshakeMaxDegraded {
		t.Fatalf("L2 来源的握手并发上限应为 %d，实际放进 %d 个", sourceHandshakeMaxDegraded, ok)
	}
	for i := range slots {
		slots[i].release()
	}
}

// 灰名单不会进内核层的丢弃集合。
func TestGreylistNeverReachesKernelDenySet(t *testing.T) {
	resetGrey(t)
	newTestGuard(t)
	k := newRulesKit(t)
	applyRules(t, "p", k, snap(1, greyRule(1, "198.51.100.0/24", defrules.LevelTarpit), denyRule(2, "203.0.113.0/24", 4)))
	es := allRuleEntries(time.Now())
	if len(es) != 1 || es[0].ID != 2 {
		t.Fatalf("内核层只该拿到丢弃规则：%+v", es)
	}
}

// 灰名单包里带着旧节点不认识的 Op：已升级的节点能解码与应用，条数计入回执。
func TestGreyBundleAppliesAndReports(t *testing.T) {
	resetGrey(t)
	k := newRulesKit(t)
	res, err := (&NativeCore{}).ApplyPanelRules("p", k.pkg(t, snap(1, greyRule(1, "198.51.100.0/24", defrules.LevelDegrade), greyRule(2, "192.0.2.0/24", defrules.LevelTarpit))))
	if err != nil || res.Rules != 2 || res.Added != 2 {
		t.Fatalf("回执不对：%+v %v", res, err)
	}
}

// 热路径：有灰名单但没命中时不分配。
func TestGreylistLookupAllocatesNothing(t *testing.T) {
	resetGrey(t)
	newTestGuard(t)
	k := newRulesKit(t)
	applyRules(t, "p", k, snap(1, greyRule(1, "198.51.100.0/24", defrules.LevelDegrade)))
	conn := tcpConn("192.0.2.1")
	if n := testing.AllocsPerRun(1000, func() { denyBySourceRules(conn) }); n != 0 {
		t.Fatalf("有灰名单但没命中时分配 %v", n)
	}
}

// seedFloor 直接调用：只认 L2 / L3；记下最近确认的级别，让最短停留期生效；守卫自己出 panic 时放行、不报告改了分数。
func TestSeedFloorDirect(t *testing.T) {
	resetGrey(t)
	g, clk := newTestGuard(t)
	for _, lvl := range []uint8{0, 1, 4, 5, 9} {
		if g.seedFloor(netip.MustParseAddr("198.51.100.1"), lvl) {
			t.Fatalf("级别 %d 不该抬分", lvl)
		}
	}
	if entryOf(g, "198.51.100.1") != nil {
		t.Fatal("非灰名单级别不该建条目")
	}

	if !g.seedFloor(netip.MustParseAddr("198.51.100.2"), defrules.LevelTarpit) {
		t.Fatal("L3 应抬分")
	}
	e := entryOf(g, "198.51.100.2")
	if e == nil || e.peak != 3 || !e.peakAt.Equal(clk.now()) {
		t.Fatalf("应记下确认的级别与时间：%+v", e)
	}
	if g.seedFloor(netip.MustParseAddr("198.51.100.2"), defrules.LevelDegrade) {
		t.Fatal("已经更高的分数不该被改")
	}

	g.faultHook = func() { panic("injected") }
	if g.seedFloor(netip.MustParseAddr("198.51.100.3"), defrules.LevelDegrade) {
		t.Fatal("守卫自己出 panic 时不该报告改了分数")
	}
	g.faultHook = nil
	if entryOf(g, "198.51.100.3") != nil {
		t.Fatal("panic 之前不该建条目")
	}
}
