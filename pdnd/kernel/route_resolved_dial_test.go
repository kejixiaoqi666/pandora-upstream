package kernel

// 分流为域名目标做过的解析一路带到拨号与发包（outbound.Routed）：直连只连分流判过的地址，不再查第二次 DNS；
// 命中的是 IP 类规则时只连满足它的那部分地址，再按 domain_strategy 取舍，取舍后没有地址就连不上。

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
)

// familyEchoTCP 起一个双栈 TCP 端点：每条连接读一个字节，回它是从哪一族连进来的（"4" / "6"）。
func familyEchoTCP(t *testing.T) uint16 {
	t.Helper()
	if addrs, _ := net.DefaultResolver.LookupNetIP(context.Background(), "ip", "localhost"); len(addrs) < 2 {
		t.Skipf("localhost 只解析出 %v，需要 IPv4 与 IPv6 各一个", addrs)
	}
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				var b [1]byte
				if _, err := io.ReadFull(conn, b[:]); err != nil {
					return
				}
				family := "6"
				if conn.LocalAddr().(*net.TCPAddr).IP.To4() != nil {
					family = "4"
				}
				_, _ = conn.Write([]byte(family))
			}()
		}
	}()
	return uint16(ln.Addr().(*net.TCPAddr).Port)
}

// dialFamilyViaSS2022 经 SS2022 入站连 target，返回连进端点的地址族；连不上返回空。
func dialFamilyViaSS2022(t *testing.T, routing *core.Routing, target M.Socksaddr) string {
	t.Helper()
	user := core.User{ID: 6631, UUID: "routed-dial"}
	c, port, tag := startUOTRouteCore(t, "shadowsocks-2022", routing, true, user)
	a, ok := deviceWiringAdapter(t, c, tag).(*ss2022Adapter)
	if !ok {
		t.Fatal("不是 SS2022 适配器")
	}
	conn := ss2022DialClient(t, uotRouteSS2022Method, ss2022TestClientPSKs(a, user.UUID), fmt.Sprintf("127.0.0.1:%d", port), target, nil)
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte("x")); err != nil {
		return ""
	}
	var b [1]byte
	if _, err := io.ReadFull(conn, b[:]); err != nil {
		return ""
	}
	return string(b[:])
}

// routedRouting：一个按 strategy 解析的直连 d；routes 之外兜底 final。
func routedRouting(strategy, final string, routes ...core.Route) *core.Routing {
	return &core.Routing{
		Outbounds: []core.Outbound{{Tag: "d", Type: "direct", Settings: map[string]any{"domain_strategy": strategy}}},
		Routes:    routes, Final: final,
	}
}

// TCP 经真实 NativeCore（SS2022）：localhost 解析出 127.0.0.1 与 ::1。改前直连拿到域名再按 domain_strategy 自己解析，
// 连上的是策略排在前面的那个，不一定是规则判过的：「::1 → 直连、兜底拦截」时 prefer_ipv4 连到 127.0.0.1（不在白名单）。
func TestTCPDialUsesRoutedAddrs(t *testing.T) {
	port := familyEchoTCP(t)
	byName := M.Socksaddr{Fqdn: "localhost", Port: port}
	only6 := core.Route{Matcher: map[string]any{"ip_cidr": "::1/128"}, OutboundTag: "d"}
	only4 := core.Route{Matcher: map[string]any{"ip_cidr": "127.0.0.0/8"}, OutboundTag: "d"}
	blockV6 := core.Route{Matcher: map[string]any{"ip_cidr": "::1/128"}, OutboundTag: BlockTag}
	audited6, audited4 := only6, only4 // 带审计编号：选出站走同一次匹配（route.Engine.Route），解析照样带到拨号
	audited6.Audit, audited4.Audit = 21, 22
	for _, tc := range []struct {
		name    string
		routing *core.Routing
		target  M.Socksaddr
		want    string
	}{
		{"::1 → 直连，兜底拦截，prefer_ipv4：只连 ::1", routedRouting(outbound.StrategyPreferIPv4, BlockTag, only6), byName, "6"},
		{"127/8 → 直连，兜底拦截，prefer_ipv6：只连 127.0.0.1", routedRouting(outbound.StrategyPreferIPv6, BlockTag, only4), byName, "4"},
		{"带审计的 ::1 → 直连，兜底拦截，prefer_ipv4：只连 ::1", routedRouting(outbound.StrategyPreferIPv4, BlockTag, audited6), byName, "6"},
		{"带审计的 127/8 → 直连，兜底拦截，prefer_ipv6：只连 127.0.0.1", routedRouting(outbound.StrategyPreferIPv6, BlockTag, audited4), byName, "4"},
		{"::1 → 直连，ipv4_only：取舍后没有地址，连不上", routedRouting(outbound.StrategyIPv4Only, BlockTag, only6), byName, ""},
		{"比过拦截规则落到兜底：全部地址照策略", routedRouting(outbound.StrategyPreferIPv6, "d", core.Route{Matcher: map[string]any{"ip_cidr": "192.0.2.0/24"}, OutboundTag: BlockTag}), byName, "6"},
		{"对照：目标是 IP，不受影响", routedRouting(outbound.StrategyPreferIPv6, BlockTag, only4), M.ParseSocksaddrHostPort("127.0.0.1", port), "4"},
		{"::1 拦截、兜底直连：::1%lo 绕不过", routedRouting(outbound.StrategyPreferIPv4, "d", blockV6), M.Socksaddr{Fqdn: "::1%lo", Port: port}, ""},
		{"::1 拦截、兜底直连：[::1%lo] 绕不过", routedRouting(outbound.StrategyPreferIPv4, "d", blockV6), M.Socksaddr{Fqdn: "[::1%lo]", Port: port}, ""},
		{"对照：::1 拦截、兜底直连，127.0.0.1 照常", routedRouting(outbound.StrategyPreferIPv4, "d", blockV6), M.ParseSocksaddrHostPort("127.0.0.1", port), "4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := dialFamilyViaSS2022(t, tc.routing, tc.target); got != tc.want {
				t.Fatalf("连进端点的族 %q，期望 %q（空表示连不上）", got, tc.want)
			}
		})
	}
}

// 分流解析过的名字，直连不再查第二次 DNS：规则用的解析器答 rebind.test → 127.0.0.1（白名单里），直连自己的系统
// 解析答不出这个名字。改前直连再解析一次，连不上（换成会答别的地址的 DNS，就是连到没判过的地址）；改后用分流时
// 的结果连上，规则解析器只被问一次。
func TestTCPDialNoSecondLookup(t *testing.T) {
	port := familyEchoTCP(t)
	up := &countingUpstream{table: map[string][]netip.Addr{"rebind.test": {netip.MustParseAddr("127.0.0.1")}}}
	rl := useRuleResolver(t, up)
	routing := routedRouting(outbound.StrategyPreferIPv4, BlockTag, core.Route{Matcher: map[string]any{"ip_cidr": "127.0.0.0/8"}, OutboundTag: "d"})
	if got := dialFamilyViaSS2022(t, routing, M.Socksaddr{Fqdn: "rebind.test", Port: port}); got != "4" {
		t.Fatalf("连进端点的族 %q，期望按分流时的 127.0.0.1 连上", got)
	}
	if n := rl.asked("rebind.test"); n != 1 {
		t.Fatalf("分流解析了 %d 次，期望 1 次", n)
	}
}

// UDP：全部走 resolveUDPAddr 的路径（hy2、TUIC、SOCKS5、VMess、VMess XUDP、Trojan、VLESS、SS、Juicity）发往 localhost，
// 「::1 → 直连、兜底拦截」、prefer_ipv4。改前分流按「有地址是 ::1」放行，发包时直连按策略挑 127.0.0.1（回显 x4）；
// 改后只发往 ::1（回显 x6）。SOCKS5、VMess 的 UDP 也在这里：它们经租约拿到的解析就是带着分流结果的那份。
func TestUDPSendUsesRoutedAddrs(t *testing.T) {
	port := familyEchoUDP(t)
	target := M.Socksaddr{Fqdn: "localhost", Port: port}
	routing := routedRouting(outbound.StrategyPreferIPv4, BlockTag, core.Route{Matcher: map[string]any{"ip_cidr": "::1/128"}, OutboundTag: "d"})
	for _, proto := range udpFamilyProtos(target) {
		t.Run(proto.name, func(t *testing.T) {
			user := core.User{ID: 7312, UUID: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7412"}
			_, inPort, _ := startLifecycleCore(t, lifecycleProto{name: proto.inbound, raw: proto.raw(t), routing: routing}, []core.User{user})
			pc := proto.open(t, proto.inbound, inPort, user)
			if got := familyEcho(pc, target, 3); got != "x6" {
				t.Fatalf("回显 %q，期望 \"x6\"（只发往规则判过的 ::1）", got)
			}
		})
	}
}

// 同一个 UDP 会话后面换目标（hy2、TUIC 的逐包复查 udpRouteGuard，SS 的 routeAllows）：首包发往 ::1 字面量建上游
// （双栈 socket），再发往 localhost。复查时分流的解析要随这个包带到发包：不带的话直连按 prefer_ipv4 自己解析，
// 发往 127.0.0.1（不在「::1 → 直连」里），回显 x4。
func TestUDPLaterTargetUsesRoutedAddrs(t *testing.T) {
	port := familyEchoUDP(t)
	first := M.ParseSocksaddrHostPort("::1", port)
	later := M.Socksaddr{Fqdn: "localhost", Port: port}
	routing := routedRouting(outbound.StrategyPreferIPv4, BlockTag, core.Route{Matcher: map[string]any{"ip_cidr": "::1/128"}, OutboundTag: "d"})
	// SS 的会话解析缓存设成 0：同一目标后面的包每次都重解，用的是复查时记下的那份分流结果（routedVia）。
	origTTL := ssUDPResolveTTL
	ssUDPResolveTTL = 0
	t.Cleanup(func() { ssUDPResolveTTL = origTTL })
	for _, proto := range udpFamilyProtos(first) {
		if proto.name != "hysteria2" && proto.name != "tuic" && proto.name != "shadowsocks" {
			continue // 其余协议一个会话一个目标，或每个目标各建上游（上面的用例已覆盖）
		}
		t.Run(proto.name, func(t *testing.T) {
			user := core.User{ID: 7313, UUID: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7413"}
			_, inPort, _ := startLifecycleCore(t, lifecycleProto{name: proto.inbound, raw: proto.raw(t), routing: routing}, []core.User{user})
			pc := proto.open(t, proto.inbound, inPort, user)
			if got := familyEcho(pc, first, 3); got != "x6" {
				t.Fatalf("首包回显 %q，期望 \"x6\"", got)
			}
			if got := familyEcho(pc, later, 5); got != "x6" { // SS 第一次比到 IP 规则只查缓存、丢包，多发几次
				t.Fatalf("换目标后回显 %q，期望 \"x6\"（只发往规则判过的 ::1）", got)
			}
			if got := familyEcho(pc, later, 3); got != "x6" {
				t.Fatalf("同一目标再发（不再复查）回显 %q，期望 \"x6\"", got)
			}
		})
	}
}

// twoAddrEchoUDP 在 127.0.0.1 与 127.0.0.2 的同一个端口上各起一个 UDP 回显，回显后面补上收包的是哪一个（"1" / "2"）。
func twoAddrEchoUDP(t *testing.T) uint16 {
	t.Helper()
	for range 20 {
		a, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := a.LocalAddr().(*net.UDPAddr).Port
		b, err := net.ListenPacket("udp4", fmt.Sprintf("127.0.0.2:%d", port))
		if err != nil {
			_ = a.Close()
			continue
		}
		for pc, tag := range map[net.PacketConn]string{a: "1", b: "2"} {
			t.Cleanup(func() { _ = pc.Close() })
			go func() {
				buf := make([]byte, 2048)
				for {
					n, from, err := pc.ReadFrom(buf)
					if err != nil {
						return
					}
					_, _ = pc.WriteTo(append(buf[:n:n], tag...), from)
				}
			}()
		}
		return uint16(port)
	}
	t.Fatal("找不到 127.0.0.1 与 127.0.0.2 同时空着的端口")
	return 0
}

// 会话的地址缓存只在同一次分流时命中：A 发通（缓存 A 的地址 127.0.0.1）；换到 B，分流放行但挑不到地址（B 只有 ::1，
// 上游是 udp4），地址缓存仍是 A；规则热换成只许 127.0.0.2，再发 A：重新分流交回的 Use 是 [127.0.0.2]，包要发往 .2。
// 改前缓存只比目标名，照旧发往 .1（审查探针复现：hy2、TUIC 与 SS 都是）。
func TestUDPAddrCacheBoundToRouted(t *testing.T) {
	port := twoAddrEchoUDP(t)
	up := &countingUpstream{table: map[string][]netip.Addr{
		"a.test": {netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("127.0.0.2")},
		"b.test": {netip.MustParseAddr("::1")},
	}}
	useRuleResolver(t, up)
	routes := func(v4 string) *core.Routing {
		return routedRouting(outbound.StrategyPreferIPv4, BlockTag,
			core.Route{Matcher: map[string]any{"ip_cidr": v4}, OutboundTag: "d"},
			core.Route{Matcher: map[string]any{"ip_cidr": "::1/128"}, OutboundTag: "d"})
	}
	a, b := M.Socksaddr{Fqdn: "a.test", Port: port}, M.Socksaddr{Fqdn: "b.test", Port: port}
	for _, proto := range udpFamilyProtos(a) {
		if proto.name != "hysteria2" && proto.name != "tuic" && proto.name != "shadowsocks" {
			continue
		}
		t.Run(proto.name, func(t *testing.T) {
			user := core.User{ID: 7314, UUID: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7414"}
			c, inPort, tag := startLifecycleCore(t, lifecycleProto{name: proto.inbound, raw: proto.raw(t), routing: routes("127.0.0.0/8")}, []core.User{user})
			pc := proto.open(t, proto.inbound, inPort, user)
			if got := familyEcho(pc, a, 3); got != "x1" {
				t.Fatalf("A 回显 %q，期望 \"x1\"", got)
			}
			if got := familyEcho(pc, b, 3); got != "" { // udp4 上游发不出 ::1：分流放行、挑地址失败
				t.Fatalf("B 回显 %q，应发不出去", got)
			}
			if err := c.SetRouting(tag, routes("127.0.0.2/32")); err != nil {
				t.Fatal(err)
			}
			if got := familyEcho(pc, a, 5); got != "x2" {
				t.Fatalf("换回 A 回显 %q，期望 \"x2\"（重新分流后只许 127.0.0.2）", got)
			}
		})
	}
}

// UDP 会话首包就发往域名：建会话时先复查（hy2 / TUIC 的 newUDPRouteGuard、SS 的 establishUDPSession）再建上游
// （ListenUDP 又分流一次），第二次要用第一次的结果（ctx 里的 Routed），分流只解析这个名字一次；首包发出时也不再解析。
// 不带的话建上游时再问一次（缓存命中也算一次）：两次之间 DNS 换了答案，会话的出站与第一个包的地址就各按一份判。
func TestUDPFirstDomainRoutesOnce(t *testing.T) {
	port := twoAddrEchoUDP(t)
	up := &countingUpstream{table: map[string][]netip.Addr{"first.test": {netip.MustParseAddr("127.0.0.1")}}}
	routing := routedRouting(outbound.StrategyPreferIPv4, BlockTag, core.Route{Matcher: map[string]any{"ip_cidr": "127.0.0.0/8"}, OutboundTag: "d"})
	target := M.Socksaddr{Fqdn: "first.test", Port: port}
	for _, proto := range udpFamilyProtos(target) {
		if proto.name != "hysteria2" && proto.name != "tuic" && proto.name != "shadowsocks" {
			continue // 其余协议建上游时只分流一次（Runtime.ListenUDP）
		}
		t.Run(proto.name, func(t *testing.T) {
			rl := useRuleResolver(t, up)
			user := core.User{ID: 7315, UUID: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7415"}
			_, inPort, _ := startLifecycleCore(t, lifecycleProto{name: proto.inbound, raw: proto.raw(t), routing: routing}, []core.User{user})
			pc := proto.open(t, proto.inbound, inPort, user)
			if got := familyEcho(pc, target, 3); got != "x1" {
				t.Fatalf("回显 %q，期望 \"x1\"", got)
			}
			if n := rl.asked("first.test"); n != 1 {
				t.Fatalf("分流解析了 first.test %d 次，期望 1 次", n)
			}
		})
	}
}

// 不经出站租约的裸 socket（只有测试替身走到）发往域名：ctx 里有同名的分流结果就取它的 Use，不再系统解析。
// 名字用 .invalid（系统解析答不出），All 的第一个不在 Use 里：不看 Routed 就解析失败，取 All 就发错地址。
func TestResolveUDPAddrBareSocketUsesRouted(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	use := netip.MustParseAddr("192.0.2.7")
	ctx := outbound.WithRouted(context.Background(), outbound.NewRouted("routed.invalid", []netip.Addr{netip.MustParseAddr("192.0.2.8"), use}, []netip.Addr{use}))
	addr, err := resolveUDPAddr(ctx, pc, M.Socksaddr{Fqdn: "routed.invalid", Port: 53})
	if err != nil || addr.String() != "192.0.2.7:53" {
		t.Fatalf("应发往分流判过的 192.0.2.7:53，实际 %v / %v", addr, err)
	}
}
