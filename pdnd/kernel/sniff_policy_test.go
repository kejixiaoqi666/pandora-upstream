package kernel

// 按需嗅探的口径（#117 审查）：嗅出的域名、协议只能多拦不能少拦；嗅探期间热换分流照常拨号；UDP 会话换目标时
// 新目标的首包也过 QUIC 嗅探；经真实的 hy2 / TUIC / SS2022 入站，会话复查按嗅探后实际走的出站。

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

// sniffPolicyPlane 同 sniffTestPlane，另外多一个直连出站 d2（让「走哪个直连」看得出会话实际走了哪条规则）。
func sniffPolicyPlane(t *testing.T, routes ...core.Route) *routedDataPlane {
	t.Helper()
	rt, err := Build(&core.Routing{Outbounds: []core.Outbound{{Tag: "d2", Type: "direct"}}, Routes: routes})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return &routedDataPlane{current: rt}
}

// expectNoAccept：上游在 wait 内没被拨到。
func expectNoAccept(t *testing.T, srv *sniffUpstreamServer, wait time.Duration) {
	t.Helper()
	_ = srv.ln.(*net.TCPListener).SetDeadline(time.Now().Add(wait))
	if c, err := srv.ln.Accept(); err == nil {
		_ = c.Close()
		t.Fatal("被拦的连接拨到了上游")
	}
}

// 伪造 SNI 不能放宽拦截：「域名 → 直连」排在「端口 → 拦截」前面时，客户端直连被拦端口上的 IP、先发一个 SNI 为
// 放行域名的 ClientHello，改前会被拨通（Opus 审查 B1）。嗅探前已判成 block 的直接拦，不嗅探。
func TestForgedSNICannotLoosenBlock(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	srv := newSniffUpstreamServer(t)
	addr := srv.ln.Addr().(*net.TCPAddr)
	dest := M.SocksaddrFrom(netip.MustParseAddr("127.0.0.1"), uint16(addr.Port))
	plane := sniffTestPlane(t,
		core.Route{Matcher: map[string]any{"domain_suffix": "example.com"}, OutboundTag: DirectTag},
		core.Route{Matcher: map[string]any{"port": int(dest.Port)}, OutboundTag: BlockTag})
	meta := route.Meta{IP: dest.Addr, Port: dest.Port, Network: "tcp", Protocol: "vless"}
	conn, err := plane.DialTCP(context.Background(), meta, dest)
	if err == nil {
		defer conn.Close()
		_, _ = conn.Write(sniffClientHello(t, "www.example.com"))
	}
	expectNoAccept(t, srv, 300*time.Millisecond)
}

// 嗅探前放行、嗅探后判成 block 的照样拦；嗅出别的域名照常拨原目标。
func TestSniffedDomainCanStillBlock(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	srv := newSniffUpstreamServer(t)
	addr := srv.ln.Addr().(*net.TCPAddr)
	dest := M.SocksaddrFrom(netip.MustParseAddr("127.0.0.1"), uint16(addr.Port))
	plane := sniffTestPlane(t, core.Route{Matcher: map[string]any{"domain_suffix": "bad.example"}, OutboundTag: BlockTag})
	meta := route.Meta{IP: dest.Addr, Port: dest.Port, Network: "tcp", Protocol: "vless"}

	bad, err := plane.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer bad.Close()
	if _, err := bad.Write(sniffClientHello(t, "www.bad.example")); err == nil {
		t.Fatal("嗅出拦截的域名，写应失败")
	}
	expectNoAccept(t, srv, 200*time.Millisecond)

	good, err := plane.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer good.Close()
	if _, err := good.Write(sniffClientHello(t, "www.good.example")); err != nil {
		t.Fatal(err)
	}
	srv.accept(t)
}

// 嗅探期间分流热换：旧 runtime 已经关了（出站集合关掉后什么都拨不出去），拨号要用拨号这一刻的 runtime；而且原始目标
// 要在新规则上再判一次（GPT 审查阻塞）：旧规则放行，等 ClientHello 时换成「good.example → direct、目标端口 → block」，
// 客户端报 good.example，改前按嗅探后的 meta 直接选路、拨通了本该按端口拦的连接。TCP、UDP 各一遍；新规则放行的一格
// 守的是「用拨号这一刻的 runtime」（用嗅探开始时的旧 runtime 拨不出去）。
func TestSniffHotSwapUsesNewRules(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	old := []core.Route{{Matcher: map[string]any{"domain_suffix": "bad.example"}, OutboundTag: BlockTag}}
	for _, network := range []string{"tcp", "udp"} {
		for _, blocked := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/新规则按端口拦=%v", network, blocked), func(t *testing.T) {
				var dest M.Socksaddr
				var srv *sniffUpstreamServer
				var dst *sniffUDPTarget
				if network == "tcp" {
					srv = newSniffUpstreamServer(t)
					dest = M.SocksaddrFromNet(srv.ln.Addr())
				} else {
					dst = newSniffUDPTarget(t)
					dest = M.SocksaddrFromNet(dst.target.LocalAddr())
				}
				routes := old
				if blocked {
					routes = []core.Route{
						{Matcher: map[string]any{"domain_suffix": "good.example"}, OutboundTag: DirectTag},
						{Matcher: map[string]any{"port": int(dest.Port)}, OutboundTag: BlockTag},
					}
				}
				plane := sniffTestPlane(t, old...)
				meta := route.Meta{IP: dest.Addr, Port: dest.Port, Network: network, Protocol: "vless"}
				swap := func() {
					next, err := Build(&core.Routing{Routes: routes})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = next.Close() })
					_ = plane.swap(next).Close() // 同 nativecore 热换分流：换上新的、关掉旧的
				}
				if network == "tcp" {
					conn, err := plane.DialTCP(context.Background(), meta, dest)
					if err != nil {
						t.Fatal(err)
					}
					defer conn.Close()
					swap()
					_, err = conn.Write(sniffClientHello(t, "www.good.example"))
					if blocked {
						expectNoAccept(t, srv, 300*time.Millisecond)
						return
					}
					if err != nil {
						t.Fatalf("热换之后拨号失败：%v", err)
					}
					srv.accept(t)
					return
				}
				conn, err := plane.ListenUDP(context.Background(), meta, dest)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				swap()
				for _, p := range sniffQUICInitials(t, "www.good.example") {
					_, _ = conn.WriteTo(p, dest.UDPAddr())
				}
				pkts, _ := udpTargetReceived(dst.target, 300*time.Millisecond)
				if blocked != (pkts == 0) {
					t.Fatalf("新规则按端口拦=%v，目标收到 %d 个包", blocked, pkts)
				}
			})
		}
	}
}

// hy2 / TUIC 真入站，「quic → block」：先发一个不是 QUIC 的包把会话定成直连，再往别的目标发 QUIC Initial，
// 新目标的首包要过嗅探、被拦（Opus 审查 Y3）。
func TestQUICUDPNewDestinationIsSniffed(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	pkts := sniffQUICInitials(t, "video.example.com")
	for _, protocol := range []string{"hysteria2", "tuic"} {
		t.Run(protocol, func(t *testing.T) {
			echo := hy2EchoUDP(t)
			sink, count := startSSRouteSink(t)
			plane := sniffTestPlane(t, core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag})
			pc := startRouteGuardInbound(t, protocol, plane)
			routeGuardRoundTrip(t, pc, echo, "not-quic")
			for _, p := range pkts {
				if _, err := pc.WriteTo(p, sink); err != nil {
					t.Fatal(err)
				}
			}
			routeGuardRoundTrip(t, pc, echo, "not-quic-again") // 回声回来时前面的包早已过了上行
			time.Sleep(100 * time.Millisecond)
			if got := count(); got != 0 {
				t.Fatalf("发往新目标的 QUIC Initial 送达了 %d 个，应被「quic → block」拦下", got)
			}
		})
	}
}

// hy2 / TUIC 真入站：会话首包嗅出 quic 走 d2，之后发往别的目标、按规则走 direct 的包不能跟着 d2 的会话出去。
// 守卫要跟着嗅探后的出站（datagram_udp.go 的 guard.follow），去掉它这条就红（Opus 审查 Y4）。
func TestQUICUDPInboundGuardFollowsSniff(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	pkts := sniffQUICInitials(t, "video.example.com")
	for _, protocol := range []string{"hysteria2", "tuic"} {
		t.Run(protocol, func(t *testing.T) {
			quicSink, quicCount := startSSRouteSink(t)
			other, otherCount := startSSRouteSink(t)
			plane := sniffPolicyPlane(t, core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: "d2"})
			pc := startRouteGuardInbound(t, protocol, plane)
			for _, p := range pkts {
				if _, err := pc.WriteTo(p, quicSink); err != nil {
					t.Fatal(err)
				}
			}
			if ok, why := waitFor(3*time.Second, func() (bool, string) { return quicCount() == len(pkts), "QUIC 包没送达" }); !ok {
				t.Fatal(why)
			}
			for range 5 {
				if _, err := pc.WriteTo([]byte("direct-only"), other); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(200 * time.Millisecond)
			if got := otherCount(); got != 0 {
				t.Fatalf("走 direct 的包跟着 d2 的会话送达了 %d 个", got)
			}
		})
	}
}

// ss2022UDPSend 经真实的 SS2022 入站发一个 UDP 包（首包走慢路径建会话，之后走快路径），返回会话。
type ss2022UDPClient struct {
	t    *testing.T
	a    *ss2022Adapter
	u    *ssUser
	sid  uint64
	pid  uint64
	from netip.AddrPort
	sc   *ss2022UDPScratch
	buf  []byte
}

func newSS2022UDPClient(t *testing.T, plane DataPlane) *ss2022UDPClient {
	user := core.User{ID: 8903, UUID: "ss2022-sniff-policy"}
	a := startSS2022Adapter(t, "2022-blake3-aes-128-gcm", plane, nil, user)
	return &ss2022UDPClient{t: t, a: a, u: ss2022BenchUser(t, a, user.UUID), sid: 0x5eed5eed5eed5eed,
		from: netip.MustParseAddrPort("127.0.0.1:54322"), sc: new(ss2022UDPScratch), buf: make([]byte, ssUDPMaxPacket)}
}

func (c *ss2022UDPClient) send(to *net.UDPAddr, payload []byte) {
	c.t.Helper()
	c.pid++
	pkt := ss2022TestClientPacket(c.a.ipsk, c.u.MasterKey, c.sid, c.pid, time.Now(), to.AddrPort(), payload)
	if c.pid == 1 {
		if err := c.a.slowPathUDP(pkt, c.from); err != nil {
			c.t.Fatal(err)
		}
		if ok, why := waitFor(3*time.Second, func() (bool, string) {
			s := c.a.findUDPSession(ssUDPKey{sid: c.sid}, c.u)
			return s != nil && s.ready.Load(), "会话没建好"
		}); !ok {
			c.t.Fatal(why)
		}
		return
	}
	if handled, err := c.a.fastPathUDP(c.sc, pkt, c.buf, c.from); !handled || err != nil {
		c.t.Fatalf("fastPathUDP: handled=%v err=%v", handled, err)
	}
}

// SS2022 真入站，同 TestQUICUDPNewDestinationIsSniffed（routeAllows 的新目标首包嗅探）。
func TestShadowsocksUDPNewDestinationIsSniffed(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	pkts := sniffQUICInitials(t, "video.example.com")
	first, firstCount := startSSRouteSink(t)
	sink, count := startSSRouteSink(t)
	c := newSS2022UDPClient(t, sniffTestPlane(t, core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag}))
	c.send(first, []byte("not-quic"))
	if ok, why := waitFor(3*time.Second, func() (bool, string) { return firstCount() == 1, "首包没送达" }); !ok {
		t.Fatal(why)
	}
	for _, p := range pkts {
		c.send(sink, p)
	}
	c.send(first, []byte("not-quic-again"))
	if ok, why := waitFor(3*time.Second, func() (bool, string) { return firstCount() == 2, "后面的包没送达" }); !ok {
		t.Fatal(why)
	}
	time.Sleep(100 * time.Millisecond)
	if got := count(); got != 0 {
		t.Fatalf("发往新目标的 QUIC Initial 送达了 %d 个，应被「quic → block」拦下", got)
	}
}

// SS2022 真入站，同 TestQUICUDPInboundGuardFollowsSniff：建会话时记下嗅探包装（routeSniff），复查按嗅探后的出站。
func TestShadowsocksUDPInboundFollowsSniff(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	pkts := sniffQUICInitials(t, "video.example.com")
	quicSink, quicCount := startSSRouteSink(t)
	other, otherCount := startSSRouteSink(t)
	c := newSS2022UDPClient(t, sniffPolicyPlane(t, core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: "d2"}))
	for _, p := range pkts {
		c.send(quicSink, p)
	}
	if ok, why := waitFor(3*time.Second, func() (bool, string) { return quicCount() == len(pkts), "QUIC 包没送达" }); !ok {
		t.Fatal(why)
	}
	for range 5 {
		c.send(other, []byte("direct-only"))
	}
	time.Sleep(200 * time.Millisecond)
	if got := otherCount(); got != 0 {
		t.Fatalf("走 direct 的包跟着 d2 的会话送达了 %d 个", got)
	}
}

// 新目标首包的嗅探只能多拦：按目标本身已经不放的（端口 → 拦截），嗅出 quic 命中「quic → d2」也不放。
func TestUDPNewDestinationSniffOnlyTightens(t *testing.T) {
	pkts := sniffQUICInitials(t, "video.example.com")
	plane := sniffPolicyPlane(t,
		core.Route{Matcher: map[string]any{"port": 9}, OutboundTag: BlockTag},
		core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: "d2"})
	matches := func(meta route.Meta, payload []byte, tag string) bool {
		_, ok := udpRouteMatches(context.Background(), plane, meta, payload, tag)
		return ok
	}
	meta := route.Meta{IP: netip.MustParseAddr("198.51.100.20"), Port: 9, Network: "udp", Protocol: "hysteria2"}
	if matches(meta, pkts[0], "d2") {
		t.Fatal("端口已拦的目标，嗅出 quic 也不该放进 d2 的会话")
	}
	// 按目标本身走 direct：不是 QUIC 的包放进 direct 的会话；嗅出 quic（规则要 d2）的不放
	meta.Port = 443
	if !matches(meta, []byte("not-quic"), DirectTag) || matches(meta, pkts[0], DirectTag) {
		t.Fatal("direct 的会话：不是 QUIC 的包该放，嗅出 quic 的不该放")
	}
}

// 分流规则审计与嗅探：选出站、计审计都在嗅探定下来之后按补全后的 meta 做，一条连接只计一次。审计规则写在
// app_protocol 上（「TLS 直连、审计」）时按嗅出的协议计，不再计嗅探前的 meta 会命中的那条；嗅探前已判成拦截的（端口拦截带审计）直接计那条拦截规则。
func TestSniffedConnectionCountsAuditOnce(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	srv := newSniffUpstreamServer(t)
	dest := M.SocksaddrFromNet(srv.ln.Addr())
	plane := sniffTestPlane(t,
		core.Route{Matcher: map[string]any{"port": 9}, OutboundTag: BlockTag, Audit: 6},
		core.Route{Matcher: map[string]any{"app_protocol": "tls"}, OutboundTag: DirectTag, Audit: 5},
		// 嗅探前的 meta 命中的是这条：按嗅探前的计会多出一个 7
		core.Route{Matcher: map[string]any{"network": "tcp"}, OutboundTag: DirectTag, Audit: 7})
	var store auditStore
	plane.tag, plane.audits = "in", &store
	meta := route.Meta{IP: dest.Addr, Port: dest.Port, Network: "tcp", Protocol: "vless", UserID: 3}
	conn, err := plane.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if got := store.take("in"); len(got) != 0 {
		t.Fatalf("嗅探定下来之前不该计审计：%+v", got)
	}
	if _, err := conn.Write(sniffClientHello(t, "www.example.com")); err != nil {
		t.Fatal(err)
	}
	srv.accept(t)
	if got := store.take("in"); len(got) != 1 || got[0].AuditID != 5 || got[0].Hits != 1 {
		t.Fatalf("应按嗅出的 tls 计审计 5 一次：%+v", got)
	}

	meta.Port = 9
	if blocked, err := plane.DialTCP(context.Background(), meta, M.SocksaddrFrom(dest.Addr, 9)); err == nil {
		_ = blocked.Close()
		t.Fatal("端口 9 应被拦")
	}
	if got := store.take("in"); len(got) != 1 || got[0].AuditID != 6 || got[0].Hits != 1 {
		t.Fatalf("嗅探前已拦的应计拦截规则 6 一次：%+v", got)
	}

	// UDP 同理：quic 规则带审计，嗅出 quic 时计它，不计嗅探前的 meta 会命中的 network:udp 那条。
	dst := newSniffUDPTarget(t)
	udpDest := M.SocksaddrFromNet(dst.target.LocalAddr())
	uplane := sniffTestPlane(t,
		core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: DirectTag, Audit: 8},
		core.Route{Matcher: map[string]any{"network": "udp"}, OutboundTag: DirectTag, Audit: 9})
	uplane.tag, uplane.audits = "in", &store
	umeta := route.Meta{IP: udpDest.Addr, Port: udpDest.Port, Network: "udp", Protocol: "hysteria2", UserID: 3}
	pc, err := uplane.ListenUDP(context.Background(), umeta, udpDest)
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	for _, p := range sniffQUICInitials(t, "video.example.com") {
		_, _ = pc.WriteTo(p, udpDest.UDPAddr())
	}
	dst.recv(t)
	if got := store.take("in"); len(got) != 1 || got[0].AuditID != 8 || got[0].Hits != 1 {
		t.Fatalf("UDP 应按嗅出的 quic 计审计 8 一次：%+v", got)
	}
}
