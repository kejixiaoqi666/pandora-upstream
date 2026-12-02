package kernel

// 不变量 I1（DESIGN 第 1 节）：已认证的会话永不被防御层中断。
//
// 这条不能只靠「各个处置函数里都写了 good() 判断」来间接证明——DESIGN 要求的是端到端证据：
// 在 enforce 下，对一个已经认证成功的来源施加**全部**处置（降级并发、回落限流、拖延、L4 丢弃规则、
// 灰名单抬分、内核层丢弃集合），它的连接仍然连通，字节也能正常收发。
//
// 本文件覆盖两条：
//   - TestAuthenticatedSessionSurvivesAllEnforceActions：单元级全处置（含规则表与灰名单）。
//   - TestAuthenticatedSessionSurvivesEnforceThroughRealInbound：真实 Trojan TLS 入站 + enforce，
//     一边握手成功保持连接，一边对同一来源灌满敌意信号，连接照常收发。

import (
	"fmt"
	"io"
	"net/netip"
	"testing"
	"time"

	"github.com/aegispanel/nodeapi/defrules"
)

// allEnforce 是把每一级都开到 enforce、并把相关上限压到最小的配置：任何一处漏判都会立刻被下面看出。
func allEnforce(c *DefenseConfig) {
	c.Master = DefenseEnforce
	c.Levels[LevelL2] = DefenseEnforce
	c.Levels[LevelL3] = DefenseEnforce
	c.Levels[LevelL4] = DefenseEnforce
	c.Levels[LevelL5] = DefenseEnforce
}

func TestAuthenticatedSessionSurvivesAllEnforceActions(t *testing.T) {
	resetGrey(t)
	g, clk := newTestGuard(t, allEnforce)
	k := newRulesKit(t)
	ip := "198.51.100.42"
	addr := tcpConn(ip)

	// 前置条件：未认证时这些处置真的会动手（否则下面的「没事」毫无意义）。
	// 逐项分开验：规则命中会短路掉灰名单，所以先验拖延安（靠信号抬分），再验灰名单抬分，最后验规则丢弃。
	failN(g, ip, 150)
	if d := g.tarpit(tcpAddr(ip), new(guardSlot)); d == 0 {
		t.Fatal("前置条件：未认证来源应被拖延")
	}
	applyRules(t, "q", k, snap(1, greyRule(3, "198.51.100.0/24", defrules.LevelTarpit)))
	if got := scoreOf(g, ip); got < sourceTarpitScore {
		t.Fatalf("前置条件：灰名单应把分数抬到 L3 门槛，得 %v", got)
	}
	applyRules(t, "p", k, snap(1,
		denyRule(1, "198.51.100.0/24", defrules.LevelTemp),
		denyRule(2, "198.51.100.0/24", defrules.LevelLong),
	))
	if !denyBySourceRules(addr) {
		t.Fatal("前置条件：未认证来源应被 L4 / L5 规则丢弃")
	}

	// 已认证：此后任何处置都不得影响它。
	g.markGood(ip)
	if denyBySourceRules(addr) {
		t.Fatal("I1：认证成功过的来源不能被规则丢弃")
	}

	// 1) 降级并发：连开超过**正常**上限（sourceHandshakeMax = 128）的名额。若豁免失效，第 129 条就会被拒，
	//    所以这里必须越过正常上限，而不是只越过降级上限（4）——只越过 4 的话，撤掉豁免也不会红。
	var hsSlots []guardSlot
	for i := 0; i < sourceHandshakeMax*2; i++ {
		var s guardSlot
		if d := g.tarpit(tcpAddr(ip), &s); d != 0 {
			t.Fatalf("I1：认证成功过的来源不能被拖延（第 %d 次，%v）", i, d)
		}
		s.release()
		if !g.acquireHandshake(tcpAddr(ip), &s) {
			t.Fatalf("I1：认证成功过的来源握手被限（第 %d 次，正常上限 %d）", i, sourceHandshakeMax)
		}
		hsSlots = append(hsSlots, s)
	}
	for i := range hsSlots {
		hsSlots[i].release()
	}

	// 2) 回落限流：同样越过正常上限（sourceFallbackMax）。
	var fbSlots []guardSlot
	for i := 0; i < sourceFallbackMax*2; i++ {
		var s guardSlot
		if !g.acquireFallback(tcpAddr(ip), &s) {
			t.Fatalf("I1：认证成功过的来源回落被拒（第 %d 次，正常上限 %d）", i, sourceFallbackMax)
		}
		fbSlots = append(fbSlots, s)
	}
	for i := range fbSlots {
		fbSlots[i].release()
	}

	// 3) 继续灌敌意信号也不会把已认证来源拉下来。
	for _, sc := range []Scenario{ScenarioAuthFail, ScenarioTLSGarbage, ScenarioRealityReject, ScenarioMultiPort, ScenarioScannerFP} {
		for i := 0; i < 50; i++ {
			g.signal(tcpAddr(ip), sc, "")
		}
	}
	// guard 的冷却按分钟推进也不会让认证记录失效（7 天 TTL）
	clk.advance(time.Hour)
	if e := entryOf(g, ip); e == nil || !e.good(g.now()) {
		t.Fatal("I1：认证成功的记录不该在 1 小时后失效")
	}
	if denyBySourceRules(addr) {
		t.Fatal("I1：灌满敌意信号后仍不能被丢弃")
	}

	// 4) 内核层：认证成功过的来源必须在 never-block 里，且 nft 链里 never-block 排在丢弃之前。
	//    （丢弃集合里仍有那条前缀是正常的：异常只给一个来源、规则给整段；保护靠链顺序，不靠删条目。）
	r := fwBuild(fwCfg(DefenseEnforce, DefenseEnforce), func(in *fwInputs) { in.Good = []netip.Addr{netip.MustParseAddr(ip)} })
	found := false
	for _, p := range r.NeverBlock {
		if p == ip+"/32" {
			found = true
		}
	}
	if !found {
		t.Fatalf("I1：认证成功过的来源应进内核 never-block：%v", r.NeverBlock)
	}
	if _, err := r.Compile(fwNow); err != nil {
		t.Fatalf("I1：含认证来源的规则文件必须能编译：%v", err)
	}
}

// I1 的真实入站版本：Trojan TLS 入站 + 全部 enforce，一个来源先正常认证成功并保持连接，
// 然后对这个来源灌满敌意信号、把每一级都开到 enforce、给它挂上 L4/L5 规则与灰名单，
// 已建立的连接必须继续收发字节（不是「握手通过」就算）。
func TestAuthenticatedSessionSurvivesEnforceThroughRealInbound(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t, allEnforce)
	k := newRulesKit(t)
	addr := startScenarioTrojan(t, nil)
	ip := "127.0.0.1" // 测试走回环，来源固定

	// 正常用户：TLS 握手 + trojan 认证 + 一次 echo。
	conn, _, err := dialTrojanTLSClient(addr, "plain", []string{"http/1.1"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	header := []byte(trojanPasswordProof("probe-test-user") + "\r\n")
	header = append(header, 1, 1, 127, 0, 0, 1, 1, 187, '\r', '\n')
	if _, err := conn.Write(append(header, []byte("before")...)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len("before"))
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "before" {
		t.Fatalf("前置条件：认证后应能收发，得 %q %v", got, err)
	}

	// 认证成功被记下来：这里等价于适配器回调 markGood。
	g.markGood(ip)

	// 现在把所有敌意手段都打开，并持续对同一来源灌信号。
	// 断路器（I4）会拒收「命中过多认证来源」的规则包：这里先补足其它认证来源，让被覆盖的比例
	// 降到 0.5% 以下——这样规则真的会应用到表里，而不是被整包拒收跳过（那种情况下面这条测试就失去意义）。
	for i := 0; i < 500; i++ {
		g.markGood(fmt.Sprintf("198.18.%d.%d", i/256, i%256))
	}
	SetDefenseConfig(allEnforceConfig())
	applyRules(t, "p", k, snap(1,
		denyRule(1, "127.0.0.0/8", defrules.LevelTemp),
		denyRule(2, "127.0.0.0/8", defrules.LevelLong),
		greyRule(3, "127.0.0.0/8", defrules.LevelTarpit),
	))
	for _, sc := range []Scenario{ScenarioAuthFail, ScenarioTLSGarbage, ScenarioRealityReject, ScenarioMultiPort, ScenarioScannerFP} {
		for i := 0; i < 100; i++ {
			g.signal(tcpAddr(ip), sc, "")
		}
	}

	// 已建立的连接必须还能收发。
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte("after")); err != nil {
		t.Fatalf("I1：enforce 下已认证连接写失败：%v", err)
	}
	got = make([]byte, len("after"))
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "after" {
		t.Fatalf("I1：enforce 下已认证连接读失败：%q %v", got, err)
	}
}

// allEnforceConfig 返回把每一级都开到 enforce 的配置。
func allEnforceConfig() DefenseConfig {
	c := DefaultDefenseConfig()
	allEnforce(&c)
	return c
}
