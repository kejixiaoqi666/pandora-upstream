package kernel

// 分流的 IP 类规则（ip_cidr、geoip）按需解析域名目标（route.Meta.ResolveIP，runtime.go 的 withRuleResolve）：
// 经真实 NativeCore，TCP、UoT、SS 的 UDP 复查、hy2 / TUIC 的 UDP 复查各走一遍。

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/common/uot"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
)

// countingUpstream 是计数的假 DNS：按表答（没有的报 no such host），可让每次解析阻塞到 gate 关闭。
type countingUpstream struct {
	calls atomic.Int64
	table map[string][]netip.Addr
	gate  chan struct{}
}

func (u *countingUpstream) LookupNetIP(ctx context.Context, _ string, host string) ([]netip.Addr, error) {
	u.calls.Add(1)
	if u.gate != nil {
		select {
		case <-u.gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if addrs := u.table[host]; len(addrs) > 0 {
		return addrs, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

// useRuleResolver 在本测试期间把规则用的解析器换成 up 上的新缓存（冷缓存，不受别的测试影响）。
func useRuleResolver(t *testing.T, up outbound.Resolver) {
	t.Helper()
	old := ruleResolver
	ruleResolver = outbound.NewCachedResolver(up)
	t.Cleanup(func() { ruleResolver = old })
}

var loopbackCIDRs = []any{"127.0.0.0/8", "::1/128"}

// TCP 发往域名：IP 段 → 拦截的规则按解析出的地址生效（经真实 NativeCore 与 Shadowsocks 2022 客户端，localhost
// 走系统解析）。改前域名目标不比 IP 类规则，落到兜底直连，连得上；对照组没有 IP 规则，照常连得上。
func TestTCPDomainTargetHitsIPRule(t *testing.T) {
	echo := startLifecycleEcho(t, false)
	target := M.Socksaddr{Fqdn: "localhost", Port: uint16(echo.addr().Port)}
	for _, tc := range []struct {
		name    string
		routing *core.Routing
		connect bool
	}{
		{"IP 段拦截", &core.Routing{Routes: []core.Route{{Matcher: map[string]any{"ip_cidr": loopbackCIDRs}, OutboundTag: BlockTag}}}, false},
		{"没有 IP 规则", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := core.User{ID: 6611, UUID: "ip-rule-tcp"}
			c, port, tag := startUOTRouteCore(t, "shadowsocks-2022", tc.routing, true, user)
			a, ok := deviceWiringAdapter(t, c, tag).(*ss2022Adapter)
			if !ok {
				t.Fatal("不是 SS2022 适配器")
			}
			conn := ss2022DialClient(t, uotRouteSS2022Method, ss2022TestClientPSKs(a, user.UUID), fmt.Sprintf("127.0.0.1:%d", port), target, nil)
			defer conn.Close()
			err := echoOnce(conn, "ip-rule")
			if tc.connect && err != nil {
				t.Fatalf("应连得上：%v", err)
			}
			if !tc.connect && err == nil {
				t.Fatal("发往 localhost 的 TCP 应被 IP 段规则拦下，实际连通了")
			}
		})
	}
}

// UoT 发往域名：IP 段规则按解析出的任一地址命中（::1/128 → 拦截，localhost 解析出 ::1 与 127.0.0.1），同一条流上
// 发往 127.0.0.1 的照常。改前发往 localhost 的有回显。
func TestUOTDomainTargetHitsIPRule(t *testing.T) {
	echo := hy2EchoUDP(t).(*net.UDPAddr)
	if addrs, _ := net.DefaultResolver.LookupNetIP(context.Background(), "ip", "localhost"); len(addrs) < 2 {
		t.Skipf("localhost 只解析出 %v，需要 IPv4 与 IPv6 各一个", addrs)
	}
	byName := M.Socksaddr{Fqdn: "localhost", Port: uint16(echo.Port)}
	byIP := M.ParseSocksaddrHostPort("127.0.0.1", uint16(echo.Port))
	routing := &core.Routing{Routes: []core.Route{{Matcher: map[string]any{"ip_cidr": "::1/128"}, OutboundTag: BlockTag}}}
	for _, proto := range uotRouteProtos {
		t.Run(proto, func(t *testing.T) {
			user := core.User{ID: 6612, UUID: "ip-rule-uot-" + proto}
			c, port, tag := startUOTRouteCore(t, proto, routing, true, user)
			stream := openUOTStream(t, c, proto, port, tag, user)
			pc, err := (&uot.Client{Version: uot.Version}).DialConn(stream, false, byIP)
			if err != nil {
				t.Fatal(err)
			}
			if uotProbe(t, pc, byName, 500*time.Millisecond) {
				t.Fatal("发往 localhost 应被 ::1/128 的拦截规则拦下（解析出的地址里有 ::1）")
			}
			if !uotProbe(t, pc, byIP, 2*time.Second) {
				t.Fatal("发往 127.0.0.1 应照常回显")
			}
		})
	}
}

// SS 的 UDP 按目标复查在所有用户共用的读循环里，只查缓存：比到 IP 类规则而缓存没有，这个包丢掉（计 resolve），
// 后台发起一次解析；之后的包按 IP 规则判。规则：IP 段 → 直连排在「域名后缀 → 拦截」前面，兜底拦截；会话按首包
// 127.0.0.1 走直连。被丢的包要是从不发起解析，后面的包就永远被丢。
func TestSSUDPDomainTargetHitsIPRuleWithoutBlocking(t *testing.T) {
	echo := hy2EchoUDP(t).(*net.UDPAddr)
	loop := netip.MustParseAddr("127.0.0.1")
	up := &countingUpstream{table: map[string][]netip.Addr{"in.test": {loop}, "out.test": {netip.MustParseAddr("192.0.2.1")}}}
	useRuleResolver(t, up)
	// 发包路径自己的解析（与规则无关）指向回显，免得依赖系统 DNS。
	origResolve := ssUDPResolve
	ssUDPResolve = func(context.Context, net.PacketConn, M.Socksaddr) (net.Addr, error) { return echo, nil }
	t.Cleanup(func() { ssUDPResolve = origResolve })

	routing := &core.Routing{Routes: []core.Route{
		{Matcher: map[string]any{"ip_cidr": "127.0.0.0/8"}, OutboundTag: DirectTag},
		{Matcher: map[string]any{"domain_suffix": []any{"in.test", "first.test"}}, OutboundTag: BlockTag},
	}, Final: BlockTag}
	user := core.User{ID: 6613, UUID: "ip-rule-ss-udp"}
	c, _, tag := startUOTRouteCore(t, "shadowsocks", routing, true, user)
	a, ok := deviceWiringAdapter(t, c, tag).(*shadowsocksAdapter)
	if !ok {
		t.Fatal("不是 Shadowsocks 适配器")
	}
	pc := lifecycleSSUDPClient(t, a, user.UUID)
	if err := lifecycleSSUDPRoundTrip(pc, echo, "first", 2*time.Second); err != nil {
		t.Fatalf("首包发往 127.0.0.1 应走直连：%v", err)
	}
	resolveDrops, routeDrops := a.udpDrops.resolve.Load(), a.udpDrops.route.Load()
	if up.calls.Load() != 0 {
		t.Fatalf("首包是 IP，不该解析，实际 %d 次", up.calls.Load())
	}

	inTest := M.Socksaddr{Fqdn: "in.test", Port: uint16(echo.Port)}
	if _, err := pc.WriteTo([]byte("lost"), inTest); err != nil {
		t.Fatal(err)
	}
	if ok, why := waitFor(2*time.Second, func() (bool, string) {
		return a.udpDrops.resolve.Load() == resolveDrops+1, fmt.Sprintf("resolve 丢包 %d", a.udpDrops.resolve.Load()-resolveDrops)
	}); !ok {
		t.Fatalf("缓存没有时第一个包应按 resolve 丢掉：%s", why)
	}
	if ok, why := waitFor(2*time.Second, func() (bool, string) {
		return up.calls.Load() == 1, fmt.Sprintf("解析 %d 次", up.calls.Load())
	}); !ok {
		t.Fatalf("丢包的同时应在后台发起一次解析：%s", why)
	}
	// 之后的包按 IP 规则（直连，与会话一致）放行，不按后面的域名规则拦。
	if err := lifecycleSSUDPRoundTrip(pc, inTest, "in", 2*time.Second); err != nil {
		t.Fatalf("解析进了缓存，发往 in.test 应按 IP 规则走直连：%v", err)
	}
	if got := a.udpDrops.route.Load() - routeDrops; got != 0 {
		t.Fatalf("发往 in.test 的包被路由丢了 %d 个", got)
	}

	// 解析出的地址不在网段：按后面的规则（兜底拦截）判，与会话的直连不一致，丢。
	outTest := M.Socksaddr{Fqdn: "out.test", Port: uint16(echo.Port)}
	for range 5 {
		_, _ = pc.WriteTo([]byte("out"), outTest)
		time.Sleep(20 * time.Millisecond)
	}
	if ok, why := waitFor(2*time.Second, func() (bool, string) {
		return a.udpDrops.route.Load() > routeDrops, fmt.Sprintf("route 丢包 %d", a.udpDrops.route.Load()-routeDrops)
	}); !ok {
		t.Fatalf("发往 out.test 的包应按兜底拦截丢掉：%s", why)
	}
	if n := up.calls.Load(); n != 2 {
		t.Fatalf("in.test、out.test 各解析一次，实际 %d 次", n)
	}
}

// SS 的 UDP 复查：比到 IP 类规则之前就命中的包不解析、不按 resolve 丢。规则：域名后缀 → 直连排在 IP 段前面。
func TestSSUDPDomainRuleBeforeIPRuleNoResolve(t *testing.T) {
	echo := hy2EchoUDP(t).(*net.UDPAddr)
	up := &countingUpstream{}
	useRuleResolver(t, up)
	origResolve := ssUDPResolve
	ssUDPResolve = func(context.Context, net.PacketConn, M.Socksaddr) (net.Addr, error) { return echo, nil }
	t.Cleanup(func() { ssUDPResolve = origResolve })
	routing := &core.Routing{Routes: []core.Route{
		{Matcher: map[string]any{"domain_suffix": "early.test"}, OutboundTag: DirectTag},
		{Matcher: map[string]any{"ip_cidr": "192.0.2.0/24"}, OutboundTag: BlockTag},
	}, Final: DirectTag}
	user := core.User{ID: 6614, UUID: "ip-rule-ss-udp-early"}
	c, _, tag := startUOTRouteCore(t, "shadowsocks", routing, true, user)
	a := deviceWiringAdapter(t, c, tag).(*shadowsocksAdapter)
	pc := lifecycleSSUDPClient(t, a, user.UUID)
	if err := lifecycleSSUDPRoundTrip(pc, echo, "first", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := lifecycleSSUDPRoundTrip(pc, M.Socksaddr{Fqdn: "early.test", Port: uint16(echo.Port)}, "early", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if n := up.calls.Load(); n != 0 {
		t.Fatalf("域名规则先命中，不该解析，实际 %d 次", n)
	}
}

// SS 的读循环所有用户共用：规则解析卡住（DNS 不应答）时，别的用户、发往 IP 的包照常转发。改成在读循环里阻塞
// 解析，这里 B 的回显要等 A 的解析超时。
func TestSSUDPRuleResolveDoesNotBlockReadLoop(t *testing.T) {
	echo := hy2EchoUDP(t).(*net.UDPAddr)
	up := &countingUpstream{gate: make(chan struct{})}
	t.Cleanup(func() { close(up.gate) })
	useRuleResolver(t, up)
	routing := &core.Routing{Routes: []core.Route{{Matcher: map[string]any{"ip_cidr": "192.0.2.0/24"}, OutboundTag: BlockTag}}, Final: DirectTag}
	userA := core.User{ID: 6615, UUID: "ip-rule-ss-udp-a"}
	userB := core.User{ID: 6616, UUID: "ip-rule-ss-udp-b"}
	c, _, tag := startUOTRouteCore(t, "shadowsocks", routing, true, userA)
	if err := c.AddUsers(tag, []core.User{userB}); err != nil {
		t.Fatal(err)
	}
	a := deviceWiringAdapter(t, c, tag).(*shadowsocksAdapter)
	pcA := lifecycleSSUDPClient(t, a, userA.UUID)
	pcB := lifecycleSSUDPClient(t, a, userB.UUID)
	if err := lifecycleSSUDPRoundTrip(pcA, echo, "a-first", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	for range 20 {
		_, _ = pcA.WriteTo([]byte("a-stuck"), M.Socksaddr{Fqdn: "slow.test", Port: uint16(echo.Port)})
	}
	start := time.Now()
	if err := lifecycleSSUDPRoundTrip(pcB, echo, "b", 2*time.Second); err != nil {
		t.Fatalf("A 的规则解析卡住时 B 收不到回显：%v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("B 的回显用了 %v，被 A 的解析拖住", d)
	}
	if n := up.calls.Load(); n != 1 {
		t.Fatalf("同一个名字卡住时只应发起一次解析，实际 %d 次", n)
	}
}

// 一个 SS 用户发往一串不同的域名（随机子域名）、上游 DNS 卡住：后台解析只起在途上限（outbound 的
// dnsMaxPeekInflight）那么多，不再每个名字一个；超出的包和在途的包一样还不知道结果，照样按 resolve 丢，不放行
// （放行的话「IP 段 → 拦截」就能靠刷满名额绕过）。规则：192.0.2.0/24 → 拦截，兜底直连；会话按首包走直连。
func TestSSUDPRuleResolveBoundedAcrossDomains(t *testing.T) {
	echo := hy2EchoUDP(t).(*net.UDPAddr)
	sink, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sink.Close() })
	var leaked atomic.Int64
	go func() {
		buf := make([]byte, 2048)
		for {
			if _, _, err := sink.ReadFrom(buf); err != nil {
				return
			}
			leaked.Add(1)
		}
	}()
	up := &countingUpstream{gate: make(chan struct{})}
	t.Cleanup(func() { close(up.gate) })
	useRuleResolver(t, up)
	origResolve := ssUDPResolve
	ssUDPResolve = func(context.Context, net.PacketConn, M.Socksaddr) (net.Addr, error) {
		return sink.LocalAddr().(*net.UDPAddr), nil
	}
	t.Cleanup(func() { ssUDPResolve = origResolve })
	routing := &core.Routing{Routes: []core.Route{{Matcher: map[string]any{"ip_cidr": "192.0.2.0/24"}, OutboundTag: BlockTag}}, Final: DirectTag}
	user := core.User{ID: 6618, UUID: "ip-rule-ss-udp-many"}
	c, _, tag := startUOTRouteCore(t, "shadowsocks", routing, true, user)
	a := deviceWiringAdapter(t, c, tag).(*shadowsocksAdapter)
	pc := lifecycleSSUDPClient(t, a, user.UUID)
	if err := lifecycleSSUDPRoundTrip(pc, echo, "first", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	const names = 300
	resolveDrops := a.udpDrops.resolve.Load()
	for i := range names {
		_, _ = pc.WriteTo([]byte("x"), M.Socksaddr{Fqdn: fmt.Sprintf("n%d.many.test", i), Port: 53})
	}
	if ok, why := waitFor(3*time.Second, func() (bool, string) {
		got := a.udpDrops.resolve.Load() - resolveDrops
		return got == names, fmt.Sprintf("resolve 丢包 %d", got)
	}); !ok {
		t.Fatalf("%d 个还不知道结果的包应全部按 resolve 丢：%s", names, why)
	}
	time.Sleep(100 * time.Millisecond)
	if n := up.calls.Load(); n > 256 {
		t.Fatalf("上游 DNS 被同时问了 %d 次，超过在途上限 256", n)
	}
	if n := leaked.Load(); n != 0 {
		t.Fatalf("%d 个还不知道结果的包被放行了", n)
	}
}

// SS 的 UDP 上行先过用户限速、再复查路由：超速的包不复查、不为它发起解析，限速的用户刷不同域名占不到 Peek 的
// 全进程在途名额。用户 8 kbps（桶 64 KiB），发 300 个 1200 字节、各发往不同域名的包：桶只放得下约 54 个。改前
// 先复查，300 个包都去 Peek，上游被问到在途上限 256 次。
func TestSSUDPRateLimitBeforeRuleResolve(t *testing.T) {
	echo := hy2EchoUDP(t).(*net.UDPAddr)
	up := &countingUpstream{gate: make(chan struct{})}
	t.Cleanup(func() { close(up.gate) })
	useRuleResolver(t, up)
	routing := &core.Routing{Routes: []core.Route{{Matcher: map[string]any{"ip_cidr": "192.0.2.0/24"}, OutboundTag: BlockTag}}, Final: DirectTag}
	user := core.User{ID: 6619, UUID: "ip-rule-ss-udp-rate", SpeedLimit: 8}
	c, _, tag := startUOTRouteCore(t, "shadowsocks", routing, true, user)
	a := deviceWiringAdapter(t, c, tag).(*shadowsocksAdapter)
	pc := lifecycleSSUDPClient(t, a, user.UUID)
	if err := lifecycleSSUDPRoundTrip(pc, echo, "first", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	const names = 300
	payload := make([]byte, 1200)
	rateDrops, resolveDrops := a.udpDrops.rate.Load(), a.udpDrops.resolve.Load()
	for i := range names {
		_, _ = pc.WriteTo(payload, M.Socksaddr{Fqdn: fmt.Sprintf("n%d.rate.test", i), Port: 53})
	}
	if ok, why := waitFor(3*time.Second, func() (bool, string) {
		rate, resolve := a.udpDrops.rate.Load()-rateDrops, a.udpDrops.resolve.Load()-resolveDrops
		return rate+resolve >= 250, fmt.Sprintf("rate 丢 %d、resolve 丢 %d", rate, resolve) // 本机 socket 缓冲也会丢几个
	}); !ok {
		t.Fatalf("%d 个包应几乎全按 rate 或 resolve 丢：%s", names, why)
	}
	time.Sleep(100 * time.Millisecond)
	if n := up.calls.Load(); n > 80 {
		t.Fatalf("上游 DNS 被问了 %d 次：超速的包也去复查、发起了解析（桶只放得下约 54 个包）", n)
	}
}

// hy2 / TUIC 的 UDP 逐包复查（udpRouteGuard）走 routedDataPlane.SelectRoute：域名目标比到 IP 类规则时阻塞解析
// （在会话自己的上行 goroutine 里）。规则：192.0.2.0/24 → 拦截，兜底直连；会话按首包走直连。
func TestUDPRouteGuardResolvesForIPRules(t *testing.T) {
	up := &countingUpstream{table: map[string][]netip.Addr{"bad.test": {netip.MustParseAddr("192.0.2.7")}, "good.test": {netip.MustParseAddr("198.51.100.7")}}}
	useRuleResolver(t, up)
	rt, err := Build(&core.Routing{Routes: []core.Route{{Matcher: map[string]any{"ip_cidr": "192.0.2.0/24"}, OutboundTag: BlockTag}}, Final: DirectTag})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	plane := &routedDataPlane{current: rt}
	first := M.ParseSocksaddrHostPort("198.51.100.1", 53)
	g := newUDPRouteGuard(context.Background(), plane, route.Meta{Network: "udp", IP: first.Addr, Port: first.Port}, first)
	if guardAllows(g, M.Socksaddr{Fqdn: "bad.test", Port: 53}) {
		t.Fatal("bad.test 解析到 192.0.2.7，应按拦截规则丢")
	}
	good := M.Socksaddr{Fqdn: "good.test", Port: 53}
	routed, ok := g.allows(good)
	if !ok {
		t.Fatal("good.test 不在网段，应放行")
	}
	// 交回分流时的解析，发包只发往它；同一目标再发不再复查，交回的仍是这一份（会话的解析缓存过期重解时用）。
	if routed == nil || fmt.Sprint(routed.Use) != "[198.51.100.7]" || outbound.RoutedFrom(outbound.WithRouted(context.Background(), routed), "GOOD.test.") != routed {
		t.Fatalf("交回的分流解析 %+v，应是 good.test 的 [198.51.100.7]", routed)
	}
	if again, ok := g.allows(good); !ok || again != routed {
		t.Fatalf("同一目标再发交回 %+v ok=%v，应是同一份", again, ok)
	}
	if n := up.calls.Load(); n != 2 {
		t.Fatalf("应各解析一次，实际 %d 次", n)
	}
}

// 规则的按需解析受拨号的 ctx 约束（另有解析器自己的上限 5 秒）：DNS 不应答时，带 IP 规则的 TCP 拨号随 ctx
// 返回，不一直等。
func TestRuleResolveBoundedByContext(t *testing.T) {
	up := &countingUpstream{gate: make(chan struct{})}
	t.Cleanup(func() { close(up.gate) })
	useRuleResolver(t, up)
	rt, err := Build(&core.Routing{Routes: []core.Route{{Matcher: map[string]any{"ip_cidr": "192.0.2.0/24"}, OutboundTag: BlockTag}}, Final: BlockTag})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = rt.DialTCP(ctx, route.Meta{Domain: "slow.test", Port: 443, Network: "tcp"}, M.Socksaddr{Fqdn: "slow.test", Port: 443})
	if err == nil {
		t.Fatal("兜底是拦截，应失败")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("解析卡住时拨号用了 %v", d)
	}
}

// hy2 / TUIC 的逐包复查等解析随会话的 ctx（udpRouteGuard 带着它，传给 SelectRoute）：DNS 不应答、会话已结束时，
// 复查立即返回，不等解析器自己的 5 秒上限。改前复查用 context.Background()，上行 goroutine 卡满 5 秒才退。
func TestUDPRouteGuardResolveFollowsSessionCtx(t *testing.T) {
	up := &countingUpstream{gate: make(chan struct{})}
	t.Cleanup(func() { close(up.gate) })
	useRuleResolver(t, up)
	plane := selectRoutePlane(t, []core.Route{{Matcher: map[string]any{"ip_cidr": "192.0.2.0/24"}, OutboundTag: BlockTag}})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	first := M.ParseSocksaddrHostPort("198.51.100.1", 53)
	g := newUDPRouteGuard(ctx, plane, route.Meta{Network: "udp", IP: first.Addr, Port: first.Port}, first)
	start := time.Now()
	g.allows(M.Socksaddr{Fqdn: "slow.test", Port: 53})
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("会话结束后复查还等了 %v", d)
	}
}

// selectRoutePlane 建一个只有给定规则的 routedDataPlane（兜底直连），供 SelectRoute 的分配守卫与基准用。
func selectRoutePlane(tb testing.TB, routes []core.Route) *routedDataPlane {
	tb.Helper()
	rt, err := Build(&core.Routing{Routes: routes, Final: DirectTag})
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = rt.Close() })
	return &routedDataPlane{current: rt}
}

var (
	domainOnlyRoutes = []core.Route{{Matcher: map[string]any{"domain_suffix": []any{"blocked.test", "ads.test"}}, OutboundTag: BlockTag}}
	withIPRoutes     = []core.Route{
		{Matcher: map[string]any{"domain_suffix": []any{"blocked.test", "ads.test"}}, OutboundTag: BlockTag},
		{Matcher: map[string]any{"ip_cidr": "192.0.2.0/24"}, OutboundTag: BlockTag},
	}
	domainMeta = route.Meta{Domain: "www.example.test", Port: 443, Network: "udp", Protocol: "hysteria2"}
	ipMeta     = route.Meta{IP: netip.MustParseAddr("198.51.100.7"), Port: 443, Network: "udp", Protocol: "hysteria2"}
)

// 实际注入入口（routedDataPlane.SelectRoute → Runtime.withRuleResolve）在用不到按需解析时不分配：表里没有 IP 类
// 条件、或目标本身是 IP。改前无条件装一个捕获 ctx 的闭包，每次 1 次分配、24 B（逐包复查时每个换目标的包一次）。
func TestSelectRouteNoAllocWithoutIPRules(t *testing.T) {
	if raceEnabled {
		t.Skip("-race 下分配计数不准")
	}
	for _, tc := range []struct {
		name   string
		routes []core.Route
		meta   route.Meta
	}{
		{"没有 IP 类条件、域名目标", domainOnlyRoutes, domainMeta},
		{"有 IP 类条件、IP 目标", withIPRoutes, ipMeta},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plane := selectRoutePlane(t, tc.routes)
			if n := testing.AllocsPerRun(1000, func() { _, _, _ = plane.SelectRoute(context.Background(), tc.meta) }); n != 0 {
				t.Fatalf("每次 SelectRoute 分配 %v 次，期望 0", n)
			}
		})
	}
}

// BenchmarkSelectRoute 量实际注入入口的开销（含 RLock 与按需解析的注入）；「热缓存」格是有 IP 类条件、域名目标、
// 解析结果已在缓存里。
func BenchmarkSelectRoute(b *testing.B) {
	up := &countingUpstream{table: map[string][]netip.Addr{"www.example.test": {netip.MustParseAddr("198.51.100.9")}}}
	old := ruleResolver
	ruleResolver = outbound.NewCachedResolver(up)
	b.Cleanup(func() { ruleResolver = old })
	for _, tc := range []struct {
		name   string
		routes []core.Route
		meta   route.Meta
	}{
		{"无IP规则-域名", domainOnlyRoutes, domainMeta},
		{"有IP规则-IP", withIPRoutes, ipMeta},
		{"有IP规则-域名-热缓存", withIPRoutes, domainMeta},
	} {
		b.Run(tc.name, func(b *testing.B) {
			plane := selectRoutePlane(b, tc.routes)
			_, _, _ = plane.SelectRoute(context.Background(), tc.meta) // 热缓存
			b.ReportAllocs()
			for b.Loop() {
				_, _, _ = plane.SelectRoute(context.Background(), tc.meta)
			}
		})
	}
}
