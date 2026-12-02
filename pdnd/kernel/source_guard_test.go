package kernel

import (
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"
)

type guardClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *guardClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *guardClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// newTestGuard 返回装进全局的全新引擎（缺省配置、可控时钟），测试结束自动还原。
func newTestGuard(t *testing.T, mutate ...func(*DefenseConfig)) (*sourceGuard, *guardClock) {
	t.Helper()
	c := &guardClock{t: time.Unix(1_800_000_000, 0)}
	g := newSourceGuard(c.now)
	withDefense(t, g, func(cfg *DefenseConfig) {
		for _, m := range mutate {
			m(cfg)
		}
	})
	return g, c
}

func tcpAddr(ip string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(ip), Port: 40000} }

func failN(g *sourceGuard, ip string, n int) {
	for i := 0; i < n; i++ {
		g.noteFail(tcpAddr(ip))
	}
}

func keyOf(ip string) netip.Addr { return normalizeKey(netip.MustParseAddr(ip)) }

func entryOf(g *sourceGuard, ip string) *sourceEntry {
	k := keyOf(ip)
	s := g.shard(k)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries[k]
}

// handshakesOf 持锁读某个来源的在途握手名额。entryOf 返回的指针出了锁就可能被
// 入站 goroutine 改写，-race 下不能直接读字段。
func handshakesOf(g *sourceGuard, ip string) (int, bool) {
	k := keyOf(ip)
	s := g.shard(k)
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.entries[k]
	if e == nil {
		return 0, false
	}
	return e.hs, true
}

func totalEntries(g *sourceGuard) int {
	n := 0
	for i := range g.shards {
		g.shards[i].mu.Lock()
		n += len(g.shards[i].entries)
		g.shards[i].mu.Unlock()
	}
	return n
}

// hs / fb 把名额包成 (release, ok)，让测试读起来和行为一一对应。
func hs(g *sourceGuard, ip string) (func(), bool) {
	var s guardSlot
	if !g.acquireHandshake(tcpAddr(ip), &s) {
		return nil, false
	}
	return s.release, true
}

func fb(g *sourceGuard, ip string) (func(), bool) {
	var s guardSlot
	if !g.acquireFallback(tcpAddr(ip), &s) {
		return nil, false
	}
	return s.release, true
}

// ---------------------------------------------------------------------------
// 引擎：并发上限、分级、衰减、免限
// ---------------------------------------------------------------------------

// 正常来源：几十条并发握手都放行，超过上限才拒；释放后名额回来，重复释放不多还。
func TestSourceGuardHandshakeCapForUnknownSource(t *testing.T) {
	g, _ := newTestGuard(t)
	var rels []func()
	for i := 0; i < sourceHandshakeMax; i++ {
		rel, ok := hs(g, "198.51.100.7")
		if !ok {
			t.Fatalf("第 %d 条握手被拒，上限是 %d", i, sourceHandshakeMax)
		}
		rels = append(rels, rel)
	}
	if _, ok := hs(g, "198.51.100.7"); ok {
		t.Fatal("超过握手并发上限仍被放行")
	}
	if _, ok := hs(g, "198.51.100.8"); !ok {
		t.Fatal("另一个来源被连累")
	}
	rels[0]()
	rels[0]()
	if _, ok := hs(g, "198.51.100.7"); !ok {
		t.Fatal("释放后名额没回来")
	}
	if _, ok := hs(g, "198.51.100.7"); ok {
		t.Fatal("重复释放多还了名额")
	}
}

// 分数达到 L2 线后握手并发压到 4；停手后随半衰期恢复。
func TestSourceGuardDegradeAndRecover(t *testing.T) {
	g, clk := newTestGuard(t)
	ip := "203.0.113.9"
	failN(g, ip, int(sourceDegradeFails)-1)
	for i := 0; i < 10; i++ {
		rel, ok := hs(g, ip)
		if !ok {
			t.Fatalf("未到 L2 就被限制（第 %d 条）", i)
		}
		defer rel()
	}
	failN(g, ip, 2)
	if _, ok := hs(g, ip); ok {
		t.Fatal("升到 L2 后握手并发仍然放行")
	}
	clk.advance(3 * sourceFailHalfLife)
	if _, ok := hs(g, ip); !ok {
		t.Fatal("停手三个半衰期后仍被降级")
	}
}

// 认证成功过的来源免限：哪怕同一来源上同时有大量失败；记录七天后过期。
func TestSourceGuardGoodSourceExempt(t *testing.T) {
	g, clk := newTestGuard(t)
	ip := "192.0.2.50"
	g.markGood(ip)
	failN(g, ip, 500)
	for i := 0; i < sourceHandshakeMax+50; i++ {
		rel, ok := hs(g, ip)
		if !ok {
			t.Fatalf("认证成功过的来源在第 %d 条被限", i)
		}
		defer rel()
	}
	for i := 0; i < 100; i++ {
		rel, ok := fb(g, ip)
		if !ok {
			t.Fatalf("认证成功过的来源回落在第 %d 条被拒", i)
		}
		defer rel()
	}
	clk.advance(sourceGoodTTL + time.Hour)
	if entryOf(g, ip).good(g.now()) {
		t.Fatal("认证成功记录没有过期")
	}
}

// 回落：L2 来源并发 2、令牌桶 1/s 桶深 4，被并发拒掉的不耗令牌；正常来源并发 32。
func TestSourceGuardFallbackLimits(t *testing.T) {
	g, clk := newTestGuard(t)
	ip := "203.0.113.20"
	for i := 0; i < sourceFallbackMax; i++ {
		rel, ok := fb(g, ip)
		if !ok {
			t.Fatalf("正常来源第 %d 条回落被拒", i)
		}
		defer rel()
	}
	if _, ok := fb(g, ip); ok {
		t.Fatal("正常来源超过并发上限仍放行")
	}
	bad := "203.0.113.21"
	failN(g, bad, 40)
	r1, ok1 := fb(g, bad)
	r2, ok2 := fb(g, bad)
	if !ok1 || !ok2 {
		t.Fatal("L2 来源的前两条回落应放行")
	}
	if _, ok := fb(g, bad); ok {
		t.Fatal("L2 来源超过并发 2 仍放行")
	}
	r1()
	r2()
	got := 0
	for i := 0; i < 6; i++ {
		r, ok := fb(g, bad)
		if !ok {
			break
		}
		got++
		r()
	}
	if got != 2 {
		t.Fatalf("令牌耗尽前应再放行 2 条，实际 %d", got)
	}
	clk.advance(2 * time.Second)
	if r, ok := fb(g, bad); !ok {
		t.Fatal("补充令牌后应放行")
	} else {
		r()
	}
}

// IPv6 按 /64 归并；不同 /64 互不影响。
func TestSourceGuardIPv6Grouping(t *testing.T) {
	g, _ := newTestGuard(t)
	failN(g, "2001:db8:1:2::1", 20)
	failN(g, "2001:db8:1:2:aaaa::9", 20)
	var rels []func()
	for i := 0; i < sourceHandshakeMaxDegraded; i++ {
		r, ok := hs(g, "2001:db8:1:2::77")
		if !ok {
			t.Fatalf("L2 上限内第 %d 条被拒", i)
		}
		rels = append(rels, r)
	}
	// 名额在断言期间一直占着，测完统一归还。
	defer func() {
		for _, r := range rels {
			r()
		}
	}()
	if _, ok := hs(g, "2001:db8:1:2::78"); ok {
		t.Fatal("同一 /64 的信号应合并计数，L2 后并发应为 4")
	}
	if _, ok := hs(g, "2001:db8:1:3::1"); !ok {
		t.Fatal("不同 /64 被连累")
	}
}

// 非 IP 地址（管道、unix 套接字）不参与限制。
func TestSourceGuardIgnoresNonIP(t *testing.T) {
	g, _ := newTestGuard(t)
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	for i := 0; i < sourceHandshakeMax*3; i++ {
		var s guardSlot
		if !g.acquireHandshake(a.RemoteAddr(), &s) {
			t.Fatal("非 IP 地址被限制")
		}
	}
	g.noteFail(a.RemoteAddr())
	if n := totalEntries(g); n != 0 {
		t.Fatalf("非 IP 地址不该留下条目，实际 %d", n)
	}
}

// 正常流量不在表里留任何东西；扫描器造出的条目有总量上限（I8）。
func TestSourceGuardMemoryBounded(t *testing.T) {
	g, clk := newTestGuard(t)
	for i := 0; i < 5000; i++ {
		rel, _ := hs(g, net.IPv4(10, byte(i>>8), byte(i), 1).String())
		rel()
	}
	if n := totalEntries(g); n != 0 {
		t.Fatalf("握手全部成功释放后表里还有 %d 条", n)
	}
	distinct := 1_000_000
	if testing.Short() {
		distinct = 100_000
	}
	for i := 0; i < distinct; i++ {
		g.noteFail(tcpAddr(net.IPv4(byte(11+i>>24), byte(i>>16), byte(i>>8), byte(i)).String()))
		if i%4096 == 0 {
			clk.advance(time.Second)
		}
	}
	if n := totalEntries(g); n > sourceGuardMaxEntries {
		t.Fatalf("条目数 %d 超过上限 %d", n, sourceGuardMaxEntries)
	}
}

// 配置里的 max_sources 真的限制表大小，且有在途连接的条目不被淘汰（否则 release 会错位）。
func TestSourceGuardConfiguredCapKeepsBusyEntries(t *testing.T) {
	g, _ := newTestGuard(t, func(c *DefenseConfig) { c.MaxSources = 1024 })
	rel, ok := hs(g, "198.51.100.1")
	if !ok {
		t.Fatal("握手被拒")
	}
	for i := 0; i < 50000; i++ {
		g.noteFail(tcpAddr(net.IPv4(20, byte(i>>16), byte(i>>8), byte(i)).String()))
	}
	if n := totalEntries(g); n > 1024+sourceGuardShards {
		t.Fatalf("条目数 %d 超过配置上限 1024", n)
	}
	if e := entryOf(g, "198.51.100.1"); e == nil || e.hs != 1 {
		t.Fatalf("有在途握手的条目被淘汰了: %+v", e)
	}
	rel()
}

// 逐个来的信号（每次都等上一次的会话结束）也要累计：条目在两次之间不能被当成空闲删掉。
func TestSourceGuardSequentialFailuresAccumulate(t *testing.T) {
	g, clk := newTestGuard(t)
	ip := "203.0.113.200"
	for i := 0; i < 20; i++ {
		g.noteFail(tcpAddr(ip))
		rel, ok := fb(g, ip)
		if !ok {
			t.Fatalf("L2 之前第 %d 次回落被拒", i)
		}
		rel()
		clk.advance(100 * time.Millisecond)
	}
	for i := 0; i < 20; i++ {
		g.noteFail(tcpAddr(ip))
		clk.advance(100 * time.Millisecond)
	}
	first, ok := hs(g, ip)
	if !ok {
		t.Fatal("第一条握手应放行")
	}
	var rels []func()
	for i := 0; i < sourceHandshakeMaxDegraded; i++ {
		r, ok := hs(g, ip)
		if !ok {
			break
		}
		rels = append(rels, r)
	}
	if len(rels) >= sourceHandshakeMaxDegraded {
		t.Fatalf("逐次失败 40 次后应已进 L2，握手并发还放行了 %d 条", len(rels)+1)
	}
	first()
	for _, r := range rels {
		r()
	}
	clk.advance(8 * sourceFailHalfLife)
	rel, _ := hs(g, ip)
	rel()
	if entryOf(g, ip) != nil {
		t.Fatal("停手后条目没有回收")
	}
}

// ---------------------------------------------------------------------------
// 分级、三态、拖延
// ---------------------------------------------------------------------------

func TestSourceGuardLevelsFollowWeightedScore(t *testing.T) {
	g, _ := newTestGuard(t)
	ip := "198.51.100.30"
	lvl := func() uint8 { return entryOf(g, ip).levelOf(g.now()) }
	for i := 0; i < 5; i++ {
		g.signal(tcpAddr(ip), ScenarioRealityReject, "") // 5 × 1
	}
	if lvl() != 1 {
		t.Fatalf("分数 5 应是 L1，实际 L%d", lvl())
	}
	for i := 0; i < 13; i++ {
		g.signal(tcpAddr(ip), ScenarioAuthFail, "") // +26 → 31
	}
	if lvl() != 2 {
		t.Fatalf("分数 31 应是 L2，实际 L%d", lvl())
	}
	for i := 0; i < 7; i++ {
		g.signal(tcpAddr(ip), ScenarioReplayHit, "") // +35 → 66
	}
	for i := 0; i < 3; i++ {
		g.signal(tcpAddr(ip), ScenarioFallbackAbuse, "") // +30 → 96
	}
	if lvl() != 2 {
		t.Fatalf("分数 96 仍应是 L2，实际 L%d", lvl())
	}
	g.signal(tcpAddr(ip), ScenarioFallbackAbuse, "") // → 106
	if lvl() != 3 {
		t.Fatalf("分数 106 应是 L3，实际 L%d", lvl())
	}
	g.markGood(ip)
	if lvl() != 0 {
		t.Fatalf("认证成功过的来源级别应恒为 L0，实际 L%d", lvl())
	}
}

// 同一来源在窗口内对 3 个不同入站失败 → 额外 multi_port 分；同一入站重复失败不触发。
func TestSourceGuardMultiPort(t *testing.T) {
	g, clk := newTestGuard(t)
	for i := 0; i < 10; i++ {
		g.signal(tcpAddr("198.51.100.40"), ScenarioTLSGarbage, "inbound-a")
	}
	if s := entryOf(g, "198.51.100.40").score; s > 10.5 {
		t.Fatalf("同一入站重复失败不该触发 multi_port，分数 %.1f", s)
	}
	ip := "198.51.100.41"
	for _, tag := range []string{"a", "b", "c"} {
		g.signal(tcpAddr(ip), ScenarioTLSGarbage, tag)
	}
	if s := entryOf(g, ip).score; s < 17.9 {
		t.Fatalf("三个入站失败应加 multi_port 分，分数 %.1f", s)
	}
	for _, tag := range []string{"d", "e", "f"} {
		g.signal(tcpAddr(ip), ScenarioTLSGarbage, tag)
	}
	if s := entryOf(g, ip).score; s > 25 {
		t.Fatalf("窗口内 multi_port 只加一次，分数 %.1f", s)
	}
	clk.advance(2 * sourceMultiPortWindow)
	before := entryOf(g, ip).score
	for _, tag := range []string{"x", "y", "z"} {
		g.signal(tcpAddr(ip), ScenarioTLSGarbage, tag)
	}
	if entryOf(g, ip).score < before+14 {
		t.Fatal("窗口过后再次出现应再次加 multi_port 分")
	}
}

// UDP 来源在握手校验前可伪造（I10）：只计观察，不建条目、不升级。
func TestSourceGuardUDPIsObservationOnly(t *testing.T) {
	g, _ := newTestGuard(t)
	udp := &net.UDPAddr{IP: net.ParseIP("198.51.100.50"), Port: 5000}
	for i := 0; i < 500; i++ {
		g.signal(udp, ScenarioAuthFail, "tuic")
	}
	if n := totalEntries(g); n != 0 {
		t.Fatalf("UDP 来源不该留下条目，实际 %d", n)
	}
	if g.udpObserved.Load() != 500 {
		t.Fatalf("UDP 观察计数 %d", g.udpObserved.Load())
	}
	var s guardSlot
	if !g.acquireHandshake(udp, &s) {
		t.Fatal("UDP 来源不该被限制")
	}
	// 同一个 IP 的 TCP 侧已经被降级时，UDP 连接也不受握手并发限制（I10）。
	failN(g, "198.51.100.50", 60)
	for i := 0; i < sourceHandshakeMax+5; i++ {
		var us guardSlot
		if !g.acquireHandshake(udp, &us) {
			t.Fatalf("同 IP 的 TCP 侧降级后，UDP 第 %d 条仍不该被限制", i)
		}
		defer us.release()
	}
}

// 三态：L2 monitor 只计「本来会处置」，不动连接；总开关 monitor 把所有级别压成 monitor；off 完全不介入。
func TestSourceGuardModes(t *testing.T) {
	t.Run("L2 monitor", func(t *testing.T) {
		g, _ := newTestGuard(t, func(c *DefenseConfig) { c.Levels[LevelL2] = DefenseMonitor })
		failN(g, "203.0.113.60", 40)
		for i := 0; i < 20; i++ {
			rel, ok := hs(g, "203.0.113.60")
			if !ok {
				t.Fatalf("monitor 状态不该限制握手（第 %d 条）", i)
			}
			defer rel()
		}
		if g.wouldDegrade.Load() == 0 {
			t.Fatal("monitor 应记录本来会处置的次数")
		}
	})
	t.Run("master monitor caps enforce", func(t *testing.T) {
		g, _ := newTestGuard(t, func(c *DefenseConfig) { c.Master = DefenseMonitor })
		failN(g, "203.0.113.61", 40)
		for i := 0; i < 20; i++ {
			rel, ok := hs(g, "203.0.113.61")
			if !ok {
				t.Fatal("总开关 monitor 下各级都不该执行")
			}
			defer rel()
		}
		if entryOf(g, "203.0.113.61").levelOf(g.now()) != 2 {
			t.Fatal("monitor 下信号照常计分")
		}
	})
	t.Run("master off", func(t *testing.T) {
		g, _ := newTestGuard(t, func(c *DefenseConfig) { c.Master = DefenseOff })
		called := false
		g.faultHook = func() { called = true }
		failN(g, "203.0.113.62", 500)
		g.markGood("203.0.113.62")
		for i := 0; i < sourceHandshakeMax+10; i++ {
			var s guardSlot
			if !g.acquireHandshake(tcpAddr("203.0.113.62"), &s) {
				t.Fatal("off 不该限制任何连接")
			}
		}
		if called || totalEntries(g) != 0 {
			t.Fatal("off 状态下防御层的任何代码都不该运行、不该留状态")
		}
	})
}

func TestSourceGuardTarpit(t *testing.T) {
	enforce := func(c *DefenseConfig) {
		c.Levels[LevelL3] = DefenseEnforce
		c.MaxTarpitPer = 2
		c.MaxTarpitTotal = 3
		c.TarpitDelay = 1500 * time.Millisecond
	}
	t.Run("delay, per-source cap, release", func(t *testing.T) {
		g, _ := newTestGuard(t, enforce)
		ip := "203.0.113.70"
		failN(g, ip, 120)
		var s1, s2, s3 guardSlot
		if d := g.tarpit(tcpAddr(ip), &s1); d != 1500*time.Millisecond {
			t.Fatalf("L3 来源应被拖延 1.5s，实际 %v", d)
		}
		if g.tarpit(tcpAddr(ip), &s2) == 0 {
			t.Fatal("第二个拖延名额应可用")
		}
		if g.tarpit(tcpAddr(ip), &s3) != 0 {
			t.Fatal("超过每来源上限应退回不拖延")
		}
		s1.release()
		s1.release()
		if g.tarpit(tcpAddr(ip), &s3) == 0 {
			t.Fatal("释放后名额应回来")
		}
		s2.release()
		s3.release()
		if g.tarpitTotal.Load() != 0 {
			t.Fatalf("全局拖延计数应归零，实际 %d", g.tarpitTotal.Load())
		}
	})
	t.Run("global cap", func(t *testing.T) {
		g, _ := newTestGuard(t, enforce)
		var slots [4]guardSlot
		got := 0
		for i := 0; i < 4; i++ {
			ip := net.IPv4(203, 0, 114, byte(i)).String()
			failN(g, ip, 120)
			if g.tarpit(tcpAddr(ip), &slots[i]) > 0 {
				got++
			}
		}
		if got != 3 {
			t.Fatalf("全局上限 3，实际拖延了 %d 个", got)
		}
		for i := range slots {
			slots[i].release()
		}
	})
	t.Run("authenticated source is never tarpitted (I1)", func(t *testing.T) {
		g, _ := newTestGuard(t, enforce)
		ip := "203.0.113.71"
		failN(g, ip, 200)
		g.markGood(ip)
		var s guardSlot
		if g.tarpit(tcpAddr(ip), &s) != 0 {
			t.Fatal("认证成功过的来源被拖延了")
		}
	})
	t.Run("below L3 and monitor do nothing", func(t *testing.T) {
		g, _ := newTestGuard(t, enforce)
		failN(g, "203.0.113.72", 40) // L2
		var s guardSlot
		if g.tarpit(tcpAddr("203.0.113.72"), &s) != 0 {
			t.Fatal("L2 来源不该被拖延")
		}
		g2, _ := newTestGuard(t) // 缺省 L3 monitor
		failN(g2, "203.0.113.73", 150)
		if g2.tarpit(tcpAddr("203.0.113.73"), &s) != 0 || g2.wouldTarpit.Load() != 1 {
			t.Fatal("monitor 只计数、不拖延")
		}
	})
}

// ---------------------------------------------------------------------------
// 故障放行（I2）
// ---------------------------------------------------------------------------

func TestSourceGuardFailOpenOnPanic(t *testing.T) {
	g, _ := newTestGuard(t)
	g.faultHook = func() { panic("injected") }
	ip := "203.0.113.80"
	for i := 0; i < sourcePanicTrip-1; i++ {
		var s guardSlot
		if !g.acquireHandshake(tcpAddr(ip), &s) {
			t.Fatal("panic 时必须放行")
		}
		s.release()
		g.signal(tcpAddr(ip), ScenarioAuthFail, "")
		g.markGood(ip)
		var f guardSlot
		if !g.acquireFallback(tcpAddr(ip), &f) {
			t.Fatal("panic 时回落必须放行")
		}
		var tp guardSlot
		if g.tarpit(tcpAddr(ip), &tp) != 0 {
			t.Fatal("panic 时不拖延")
		}
	}
	if !g.tripped.Load() {
		t.Fatal("累计 panic 过多后应整层熄火")
	}
	calls := 0
	g.faultHook = func() { calls++ }
	var s guardSlot
	if !g.acquireHandshake(tcpAddr(ip), &s) || calls != 0 {
		t.Fatal("熄火后防御层代码不该再运行")
	}
	g.reset()
	if g.tripped.Load() {
		t.Fatal("reset 应清掉熄火状态")
	}
}

// ---------------------------------------------------------------------------
// 热路径分配（I8）
// ---------------------------------------------------------------------------

func TestSourceGuardHotPathAllocs(t *testing.T) {
	g, _ := newTestGuard(t)
	good := tcpAddr("192.0.2.10")
	g.markGood("192.0.2.10")
	bad := tcpAddr("192.0.2.11")
	failN(g, "192.0.2.11", 50)
	for name, addr := range map[string]net.Addr{"good": good, "degraded": bad} {
		allocs := testing.AllocsPerRun(1000, func() {
			var s guardSlot
			if g.acquireHandshake(addr, &s) {
				s.release()
			}
			var f guardSlot
			if g.acquireFallback(addr, &f) {
				f.release()
			}
		})
		if allocs != 0 {
			t.Fatalf("%s 来源热路径应 0 分配，实际 %.1f", name, allocs)
		}
	}
	if a := testing.AllocsPerRun(1000, func() { g.markGood("192.0.2.10") }); a != 0 {
		t.Fatalf("markGood 应 0 分配，实际 %.1f", a)
	}
}

func BenchmarkSourceGuardGoodHandshake(b *testing.B) {
	c := &guardClock{t: time.Unix(1_800_000_000, 0)}
	g := newSourceGuard(c.now)
	prevGuard, prevCfg := defaultSourceGuard, CurrentDefenseConfig()
	SetDefenseConfig(DefaultDefenseConfig())
	defaultSourceGuard = g
	defer func() { defaultSourceGuard = prevGuard; SetDefenseConfig(*prevCfg) }()
	addr := tcpAddr("192.0.2.10")
	g.markGood("192.0.2.10")
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			var s guardSlot
			if g.acquireHandshake(addr, &s) {
				s.release()
			}
		}
	})
}

// ---------------------------------------------------------------------------
// 信号映射
// ---------------------------------------------------------------------------

// 先被扫描打到 L3、之后认证成功的来源（共享出口里有真用户）：拖延对它永远是 0（I1）。
func TestSourceGuardTarpitSkipsAuthenticatedSource(t *testing.T) {
	g, _ := newTestGuard(t, func(c *DefenseConfig) { c.Levels[LevelL3] = DefenseEnforce })
	ip := "203.0.113.71"
	failN(g, ip, 150)
	var slot guardSlot
	if g.tarpit(tcpAddr(ip), &slot) == 0 {
		t.Fatal("前置条件：未认证的 L3 来源应被拖延")
	}
	slot.release()
	g.markGood(ip)
	if d := g.tarpit(tcpAddr(ip), &slot); d != 0 {
		t.Fatalf("认证成功过的来源不能被拖延，实际 %v", d)
	}
	slot.release()
}

// 最短停留：分数刚好越过阈值后，衰减到阈值以下也要等满停留期级别才降；降下来之后新的低分信号不会把旧级别拉回来。
func TestSourceGuardMinDwell(t *testing.T) {
	g, clk := newTestGuard(t)
	ip := "198.51.100.120"
	for i := 0; i < 3; i++ {
		g.signal(tcpAddr(ip), ScenarioFallbackAbuse, "") // 各 10 分
	}
	g.signal(tcpAddr(ip), ScenarioTLSGarbage, "") // 31 分，进 L2
	// 与真实路径一样先过一次 get（按时间衰减分数），再看级别。
	level := func() (uint8, float64) {
		var slot guardSlot
		g.acquireHandshake(tcpAddr(ip), &slot)
		slot.release()
		e := entryOf(g, ip)
		return e.levelOf(g.now()), e.score
	}
	if l, sc := level(); l != 2 {
		t.Fatalf("前置条件：应为 L2，实际 L%d（score=%.1f）", l, sc)
	}
	clk.advance(time.Minute)
	if l, sc := level(); sc >= sourceDegradeFails || l != 2 {
		t.Fatalf("1 分钟后分数应已低于 %v 而级别仍在停留期内保持 L2，实际 L%d score=%.1f", sourceDegradeFails, l, sc)
	}
	clk.advance(sourceMinDwell)
	if l, sc := level(); l != 1 {
		t.Fatalf("停留期过后应按分数降到 L1，实际 L%d（score=%.1f）", l, sc)
	}
	g.signal(tcpAddr(ip), ScenarioTLSGarbage, "")
	if l, sc := level(); l != 1 {
		t.Fatalf("降级后再来一个低分信号应仍是 L1，实际 L%d（score=%.1f）", l, sc)
	}
}
