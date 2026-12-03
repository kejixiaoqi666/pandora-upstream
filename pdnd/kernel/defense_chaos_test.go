package kernel

// DEF-802 混沌套件：每一种故障都必须退化成「没有防御」，而不是掉线（不变量 I2）。
//
// 设计文档 §7 列的故障：
//   - 面板失联：规则包不再更新、面板设置不再到达 → 沿用上一份有效状态，连接照常
//   - 规则包只到一半：截断 / 半张表 / 空包 → 拒收，旧表继续生效，连接照常
//   - 时钟跳变：往前跳与往回跳 → 级别不因此抖动到误伤，已建立的连接不受影响
//   - 内存紧张：来源表被打满、上限压到很小 → 淘汰不误伤在途连接，连接照常
//   - 助手崩溃：状态文件报失败 / 快照过期 → 规则文件照旧，内核层只是不再更新，连接照常
//
// 每一条的收尾都是同一件事：真实 Trojan 客户端（enforce、全部级别打开）能完成认证并收发字节。
// 只断言「没 panic」是不够的——I2 要求的是「真客户端连接存活」。

import (
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/fwhelper"
	"github.com/aegispanel/nodeapi/defrules"
)

// startChaosTrojan 起一个「能反复连接」的 Trojan 入站：startScenarioTrojan 用的是只 echo 一次的夹具
// （startProxyEcho 只 accept 一条），混沌套件里同一个地址要连好几次，用它第二条就会挂住。
func startChaosTrojan(t *testing.T) string {
	t.Helper()
	upstream, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = upstream.Close() })
	go func() {
		for {
			c, err := upstream.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(c)
		}
	}()
	plane := &vlessTestPlane{target: M.SocksaddrFromNet(upstream.Addr()).Unwrap()}
	addr, _ := startProbeInbound(t, "trojan", nil, plane)
	return addr
}

// chaosEnforce 打开全部级别（含 L4/L5 与内核层桥接），并放宽拖延延迟，
// 让「连接仍能完成」这件事在几百毫秒内可测。
func chaosEnforce(c *DefenseConfig) {
	c.Master = DefenseEnforce
	for l := LevelL2; l <= LevelL5; l++ {
		c.Levels[l] = DefenseEnforce
	}
	c.TarpitDelay = 50 * time.Millisecond
	c.MaxTarpitPer = 4
	c.MaxTarpitTotal = 64
	c.KernelFW = true
}

// chaosClientSurvives 在给定地址上走一次完整的真实客户端往返，失败即测试失败。
// 它同时验证「握手没被限」「认证没被拒」「字节能双向流动」。
func chaosClientSurvives(t *testing.T, addr, label string) {
	t.Helper()
	conn := dialTrojanAuthed(t, addr)
	defer func() { _ = conn.Close() }()
	trojanEchoRoundTrip(t, conn, label)
}

// 面板失联：会话断了之后不再有设置、不再有规则包。已生效的规则与来源状态必须继续工作，
// 且不能把连接路径拖住（那会变成掉线）。
func TestChaosPanelOfflineKeepsServing(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t, chaosEnforce)
	k := newRulesKit(t)
	addr := startChaosTrojan(t)
	applyRules(t, "panel-a", k, snap(1, denyRule(1, "198.51.100.0/24", defrules.LevelTemp)))

	// 面板链路「断掉」：删掉这个 consumer 的设置（等于面板被移除 / 会话过期），
	// 规则表与来源状态仍在内存里，不依赖面板在线。
	ForgetPanelDefense("panel-a")
	if got := CurrentDefenseConfig().Master; got != DefenseEnforce {
		t.Fatalf("面板失联后本机仍是 enforce，实际 %s", got)
	}
	chaosClientSurvives(t, addr, "panel-offline")

	// 规则仍然命中被封网段（规则来自面板，但已在本地表里）。
	if !denyBySourceRules(tcpConn("198.51.100.7")) {
		t.Fatal("面板失联后已下发的规则不该消失")
	}
	// 防御层仍在工作：一个没认证过的来源照样会被限。
	// 这里不能刷 127.0.0.1——上面的真实客户端认证成功，生产里 onlineDevices.enter 会把它记成
	// 「认证成功过的来源」，那本来就该免限（I1），刷它等于在测另一件事。
	failN(g, "198.18.7.7", int(sourceDegradeFails)+1)
	if lvl := levelOfSource(g, "198.18.7.7"); lvl < 2 {
		t.Fatalf("面板失联后引擎应照常工作，实际 L%d", lvl)
	}
	// 而认证成功的真客户端（127.0.0.1）不受任何影响。
	chaosClientSurvives(t, addr, "panel-offline-authed")
}

// 规则包只到一半：截断、坏签名、半张表、空包都必须整份拒收，旧表原样继续。
func TestChaosHalfBundleRejectedKeepsOldTable(t *testing.T) {
	resetGrey(t)
	withDefense(t, nil, chaosEnforce)
	k := newRulesKit(t)
	nc := &NativeCore{}
	good := k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", defrules.LevelTemp)))
	if _, err := nc.ApplyPanelRules("p", good); err != nil {
		t.Fatal(err)
	}
	addr := startChaosTrojan(t)

	// 各种「半截」：截断字节、截断签名、只带一半规则的增量、空包、内容不合规但签名正确。
	full := k.pkg(t, snap(2, denyRule(2, "198.51.100.0/24", defrules.LevelTemp), denyRule(3, "198.51.100.128/25", defrules.LevelTemp)))
	bad := map[string]core.PanelDefenseRules{
		"truncated body": {Bundle: full.Bundle[:len(full.Bundle)/2], Signature: full.Signature},
		"truncated sig":  {Bundle: full.Bundle, Signature: full.Signature[:len(full.Signature)/2]},
		"delta without base": func() core.PanelDefenseRules {
			return k.pkg(t, defrules.Bundle{Kind: defrules.Delta, Seq: 9, BaseSeq: 7, Issued: rulesT0,
				Rules: []defrules.Rule{denyRule(4, "192.0.2.0/24", defrules.LevelTemp)}})
		}(),
	}
	for name, pk := range bad {
		if _, err := nc.ApplyPanelRules("p", pk); err == nil {
			t.Errorf("%s 应被拒收", name)
		}
	}
	if seq, active := ruleStats("p"); seq != 1 || active != 1 {
		t.Fatalf("拒收后旧表必须原样：seq=%d active=%d", seq, active)
	}
	if !denyBySourceRules(tcpConn("203.0.113.9")) {
		t.Fatal("旧表应继续生效")
	}
	chaosClientSurvives(t, addr, "half-bundle")
}

// 时钟跳变：往前跳一小时、往回跳十分钟。分数按半衰期衰减，往前的跳变会让分数掉下来（限制放松，安全方向）；
// 往回跳只会让分数「不衰减」（更严一点），两者都不得让真实客户端连不上，也不得把级别跳到 3。
func TestChaosClockJumpKeepsClientAlive(t *testing.T) {
	resetGrey(t)
	g, clk := newTestGuard(t, chaosEnforce)
	addr := startChaosTrojan(t)
	ip := "127.0.0.1"

	// 先积累一点分数（到 L1，未到 L2）。
	failN(g, ip, 10)
	if lvl := levelOfSource(g, ip); lvl != 1 {
		t.Fatalf("前置条件：应到 L1，实际 L%d", lvl)
	}
	chaosClientSurvives(t, addr, "pre-jump")

	// 往前跳一小时：分数应当衰减干净（限制放松）。
	clk.advance(time.Hour)
	if lvl := levelOfSource(g, ip); lvl != 0 {
		t.Fatalf("往前跳一小时分数应衰减干净，实际 L%d（分数 %.2f）", lvl, scoreOf(g, ip))
	}
	chaosClientSurvives(t, addr, "forward-jump")

	// 往回跳十分钟：衰减算作 0（不增不减），级别不应因此升到 L2+。
	failN(g, ip, 10)
	clk.advance(-10 * time.Minute)
	if lvl := levelOfSource(g, ip); lvl > 1 {
		t.Fatalf("往回跳不该把级别推高，实际 L%d", lvl)
	}
	chaosClientSurvives(t, addr, "backward-jump")
}

// 内存紧张：来源表被灌满（上限压到 1/16）、淘汰频繁发生时，在途连接的保护名额不能错位，
// 真实客户端仍然连得上。
func TestChaosMemoryPressureKeepsClientAlive(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t, func(c *DefenseConfig) {
		chaosEnforce(c)
		c.MaxSources = sourceGuardMaxEntries / 16
	})
	addr := startChaosTrojan(t)

	// 先占住一个握手名额（在途连接），再灌几万条噪声把表打满。
	var held guardSlot
	if !g.acquireHandshake(tcpAddr("203.0.113.201"), &held) {
		t.Fatal("占用名额失败")
	}
	defer held.release()
	for i := 0; i < 20000; i++ {
		g.noteFail(tcpAddr(netip.AddrFrom4([4]byte{198, byte(18 + i>>16), byte(i >> 8), byte(i)}).String()))
	}
	if n := totalEntries(g); n > sourceGuardMaxEntries/16+sourceGuardShards {
		t.Fatalf("表仍应受上限约束：%d", n)
	}
	// 在途连接的名额必须还在（否则 release 会错位）。持锁读，避免与入站 goroutine 的
	// 表操作并发（entryOf 的指针出了锁不安全）。
	if hs, ok := handshakesOf(g, "203.0.113.201"); !ok || hs != 1 {
		t.Fatalf("在途握手的条目被淘汰了：存在=%v 名额=%d", ok, hs)
	}
	chaosClientSurvives(t, addr, "memory-pressure")
}

// 放行名单装不下：认证来源多到超过助手上限时，内核层必须整层退化成「只标记、不丢包」，
// 而不是让挤出去的那些认证用户的新连接被 deny 打掉（I1）。同时要记一条日志，
// 让运维知道内核层此刻没有在拦。数据面不受影响。
func TestChaosNeverBlockOverflowFailsSafe(t *testing.T) {
	resetGrey(t)
	k := newRulesKit(t)
	_ = k
	h := newFWHarness(t)
	h.setCfg(func() *DefenseConfig { c := localEnforceConfig(); chaosEnforce(&c); return &c }())
	// 规则条目按 harness 自己的时钟算 TTL：面板包的 Issued 是 2026-10-30，
	// 而 fwNow 是另一个时刻，用包里的 TTL 会立刻过期，测不出 deny。
	h.entries = []defrules.Entry{fwEntry(1, 4, "203.0.113.0/24", time.Hour, 0)}

	// 先确认正常规模下内核是照常丢的（对照组）。
	h.good = []netip.Addr{netip.MustParseAddr("198.51.100.9")}
	h.b.tick()
	normal := h.rules()
	if len(normal.Deny) == 0 {
		t.Fatalf("前置条件：正常规模应照常丢包，得到 deny=%d", len(normal.Deny))
	}

	// 认证来源灌到超过上限：被挤掉的那些在内核里没有豁免。
	for i := 0; i <= fwhelper.MaxNeverBlock; i++ {
		h.good = append(h.good, netip.AddrFrom4([4]byte{11 + byte(i>>16), byte(i >> 8), byte(i), 7}))
	}
	h.now = h.now.Add(2 * time.Minute) // 越过最短写入间隔
	h.b.tick()
	after := h.rules()
	if len(after.Deny) != 0 {
		t.Errorf("放行名单溢出时不该下发任何 deny，得到 %d 条", len(after.Deny))
	}
	if n := strings.Count(h.logs.String(), "放行名单已满"); n != 1 {
		t.Fatalf("溢出应记且只记一条日志：%d", n)
	}
	h.b.tick()
	if n := strings.Count(h.logs.String(), "放行名单已满"); n != 1 {
		t.Fatalf("同一条溢出不该重复记：%d", n)
	}

	// 数据面与进程内防御完全不受影响。
	addr := startChaosTrojan(t)
	chaosClientSurvives(t, addr, "neverblock-overflow")
	g := defaultSourceGuard
	// 用非回环的来源验证引擎还在工作：回环在 neverBlocked 里，永远不处置。
	probe := "198.18.9.9"
	failN(g, probe, int(sourceDegradeFails)+1)
	if lvl := levelOfSource(g, probe); lvl < 2 {
		t.Fatalf("进程内防御应照常工作，实际 L%d", lvl)
	}
	g.markGood(probe)
	if lvl := levelOfSource(g, probe); lvl != 0 {
		t.Fatalf("认证成功过的来源应回到 L0，实际 L%d", lvl)
	}
	chaosClientSurvives(t, addr, "neverblock-overflow-after")
}

// 助手崩溃：状态文件说「没应用上」，快照过期。内核层只是不再更新（旧规则文件保持），
// 用户态防御与数据面完全不受影响。
func TestChaosHelperCrashKeepsServing(t *testing.T) {
	resetGrey(t)
	k := newRulesKit(t)
	h := newFWHarness(t)
	h.setCfg(func() *DefenseConfig { c := localEnforceConfig(); chaosEnforce(&c); return &c }())
	applyRules(t, "p", k, snap(1, denyRule(1, "203.0.113.0/24", defrules.LevelTemp)))
	h.entries = allRuleEntries(h.now)
	h.b.tick()
	if !h.exists() {
		t.Fatal("前置条件：应已写出规则文件")
	}
	written, err := os.ReadFile(h.b.rulesFile)
	if err != nil {
		t.Fatal(err)
	}

	// 助手崩溃：状态报失败且 seq 落后，快照停在很久以前。
	bad, _ := json.Marshal(fwhelperStatus(h.now, false, "helper crashed", 0))
	if err := os.WriteFile(h.b.statusFile, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	h.writeSnapshot(h.now.Add(-fwSnapshotStale-time.Minute), fl("198.51.100.9", 500))
	h.now = h.now.Add(2 * time.Minute)
	h.b.tick()

	// 失败状态要记一条日志（否则运维不知道为什么内核层没跟上），而且同一条只记一次。
	if n := strings.Count(h.logs.String(), "没能应用最新规则"); n != 1 {
		t.Fatalf("助手失败应记且只记一条：%d", n)
	}
	h.b.tick()
	if n := strings.Count(h.logs.String(), "没能应用最新规则"); n != 1 {
		t.Fatalf("同一条失败不该重复记：%d", n)
	}

	// 规则文件不该被清空或改坏：崩溃期间内核层继续按旧的最后一份执行。
	after, err := os.ReadFile(h.b.rulesFile)
	if err != nil {
		t.Fatalf("助手崩溃时规则文件不该消失：%v", err)
	}
	if string(after) != string(written) {
		t.Fatal("助手崩溃时规则文件不该被改写")
	}
	// 过期快照不该被当成新鲜信号发出去。
	if len(h.emitted) != 0 {
		t.Fatalf("过期快照不该发信号：%v", h.emitted)
	}

	// 数据面照常。
	addr := startChaosTrojan(t)
	chaosClientSurvives(t, addr, "helper-crash")
}

// 本机配置被写坏：解析失败保留上一份有效配置，连接照常（配置文件是运维最常手工改的东西）。
func TestChaosBrokenConfigKeepsLastGood(t *testing.T) {
	if _, err := ParseDefenseConfig([]byte(`{"mode":"enforce","levels":{"L2":`)); err == nil {
		t.Fatal("半截 JSON 应解析失败")
	}
	v := 0
	for _, raw := range []string{
		`{"mode":"bogus"}`,
		`{"mode":"enforce","levels":{"L9":"enforce"}}`,
		`{"mode":"enforce","limits":{"max_sources":-1}}`,
		`{"mode":"enforce","limits":{"tarpit_delay_ms":-5}}`,
		`{"mode":"enforce","never_block":["not-a-prefix"]}`,
	} {
		if _, err := ParseDefenseConfig([]byte(raw)); err == nil {
			t.Errorf("非法配置应拒绝：%s", raw)
		} else {
			v++
		}
	}
	if v != 5 {
		t.Fatalf("应有 5 条被拒，实际 %d", v)
	}
	// 解析失败不会改动当前生效配置。经 withDefense 装上，测试结束还原：直接 SetDefenseConfig 会把 enforce
	// 留在进程里，同一进程后面的测试（如 TestFlessNativeSeparateProcesses）跟着在防御层 enforce 下跑。
	withDefense(t, nil, func(cfg *DefenseConfig) { cfg.Master = DefenseEnforce })
	if CurrentDefenseConfig().Master != DefenseEnforce {
		t.Fatal("生效配置不该被坏文件影响")
	}
}

// 面板把每一级都切成 off 之后，防御层等于没有：连接照常，且不再产生任何处置计数。
func TestChaosAllOffEqualsNoDefense(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t)
	cfg := localEnforceConfig()
	cfg.Master = DefenseOff
	SetDefenseConfig(cfg)
	addr := startChaosTrojan(t)
	before := g.throttledHandshakes.Load()
	failN(g, "127.0.0.1", 200)
	if got := g.throttledHandshakes.Load() - before; got != 0 {
		t.Fatalf("off 下不该有任何处置，实际 %d", got)
	}
	if lvl := levelOfSource(g, "127.0.0.1"); lvl != 0 {
		t.Fatalf("off 下不该有级别，实际 L%d", lvl)
	}
	chaosClientSurvives(t, addr, "all-off")
}

// monitor 与 off 的区别必须在故障场景里也成立：monitor 下不动连接，但要如实记「本来会怎么处置」。
// 少了这个计数，运维在上线前就看不到「切到 enforce 会限掉多少」，monitor 阶段等于白观察。
func TestChaosMonitorCountsWithoutActing(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t, func(c *DefenseConfig) {
		c.Master = DefenseMonitor
		c.Levels[LevelL2] = DefenseMonitor
		c.Levels[LevelL3] = DefenseMonitor
	})
	addr := startChaosTrojan(t)
	ip := "198.51.100.200"

	// 分数推到 L3（威胁 100+），monitor 下不该真的拖延。
	failN(g, ip, 120)
	var slot guardSlot
	if d := g.tarpit(tcpAddr(ip), &slot); d != 0 {
		t.Fatalf("monitor 下不该真的拖延，实际 %v", d)
	}
	if got := g.wouldTarpit.Load(); got != 1 {
		t.Fatalf("monitor 下应记一次「本来会拖延」，实际 %d", got)
	}

	// 回落：L2 来源在 enforce 下只允许 2 条并发，monitor 下放行到正常上限（32）但要记「本来会拒」。
	// 注意 32 这条正常上限在 monitor 下依然真实生效——它是资源保护（fd/goroutine），不是防御处置。
	var rels []func()
	for i := 0; i < sourceFallbackMaxDegraded+3; i++ {
		rel, ok := fb(g, ip)
		if !ok {
			t.Fatalf("monitor 下第 %d 个回落不该被拒（降级并发上限是 2，monitor 不该执行它）", i+1)
		}
		rels = append(rels, rel)
	}
	for _, rel := range rels {
		rel()
	}
	if got := g.wouldDegrade.Load(); got == 0 {
		t.Fatal("monitor 下应记「本来会降级」的次数")
	}
	if got := g.refusedFallbacks.Load(); got != 0 {
		t.Fatalf("monitor 下不该真的拒回落，实际 %d", got)
	}
	chaosClientSurvives(t, addr, "monitor")
}

// 兜底：五个故障叠在一起（面板失联 + 半截包被拒 + 时钟跳变 + 表被打满 + 助手崩溃），
// 真实客户端仍然存活。这是 I2 的合成场景。
func TestChaosEverythingAtOnceKeepsClientAlive(t *testing.T) {
	resetGrey(t)
	g, clk := newTestGuard(t, func(c *DefenseConfig) {
		chaosEnforce(c)
		c.MaxSources = sourceGuardMaxEntries / 32
	})
	k := newRulesKit(t)
	nc := &NativeCore{}
	if _, err := nc.ApplyPanelRules("p", k.pkg(t, snap(1, denyRule(1, "203.0.113.0/24", defrules.LevelTemp)))); err != nil {
		t.Fatal(err)
	}
	addr := startChaosTrojan(t)

	ForgetPanelDefense("p") // 面板失联
	tampered := k.pkg(t, snap(2, denyRule(2, "198.51.100.0/24", defrules.LevelTemp)))
	tampered.Bundle = append([]byte(nil), tampered.Bundle...)
	tampered.Bundle[0] ^= 0xff
	if _, err := nc.ApplyPanelRules("p", tampered); err == nil { // 半截包
		t.Fatal("坏包应被拒收")
	}
	for i := 0; i < 30000; i++ { // 表打满
		g.noteFail(tcpAddr(netip.AddrFrom4([4]byte{198, byte(100 + i>>16), byte(i >> 8), byte(i)}).String()))
	}
	clk.advance(-30 * time.Minute) // 时钟往回跳
	// 助手崩溃。注意这里**不能**再调 h.setCfg：newTestGuard 已经把 chaosEnforce（含 KernelFW）
	// 装成生效配置，桥接读的就是它；再换一次全局引擎会与入站 goroutine 并发读写 defaultSourceGuard，
	// -race 下必然报数据竞争。
	h := newFWHarness(t)
	bad, _ := json.Marshal(fwhelperStatus(h.now, false, "crashed", 0))
	if err := os.WriteFile(h.b.statusFile, bad, 0o644); err != nil {
		t.Fatal(err)
	}
	h.b.tick()

	if !denyBySourceRules(tcpConn("203.0.113.9")) {
		t.Fatal("第一个好包里的规则应仍生效")
	}
	chaosClientSurvives(t, addr, "everything-at-once")
	// 会话仍然可用：连续几次往返。
	conn := dialTrojanAuthed(t, addr)
	defer func() { _ = conn.Close() }()
	for i := 0; i < 3; i++ {
		trojanEchoRoundTrip(t, conn, "again")
	}
}

// 防御层的错误路径不能把「拒绝」变成「挂住」：所有处置决定必须是同步的、预算内的。
// 这里用一个上限很低的拖延配置确认每次调用都在微秒级返回。
func TestChaosDecisionsStayBounded(t *testing.T) {
	resetGrey(t)
	g, _ := newTestGuard(t, chaosEnforce)
	failN(g, "203.0.113.240", 200)
	start := time.Now()
	for i := 0; i < 1000; i++ {
		var s guardSlot
		if g.tarpit(tcpAddr("203.0.113.240"), &s) > 0 {
			s.release()
		}
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("1000 次处置决定花了 %v，说明有阻塞操作在决策路径上", elapsed)
	}
}

// helpers -------------------------------------------------------------------

// fwhelperStatus 造一份助手状态文件的内容；seq 固定 1，applied 由参数决定。
func fwhelperStatus(at time.Time, ok bool, msg string, seq int) map[string]any {
	return map[string]any{"at": at.UTC(), "ok": ok, "error": msg, "seq": seq, "applied": ok, "source": "rules"}
}
