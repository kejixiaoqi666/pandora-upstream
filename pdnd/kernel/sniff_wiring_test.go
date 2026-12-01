package kernel

// 按需嗅探接进数据面（nativecore.go 的 DialTCP / ListenUDP）与 UDP 会话的逐包路由复查（udp_route_guard.go）。

import (
	"context"
	"net"
	"net/netip"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

func sniffTestPlane(t *testing.T, routes ...core.Route) *routedDataPlane {
	t.Helper()
	rt, err := Build(&core.Routing{Routes: routes})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return &routedDataPlane{current: rt}
}

// 只有规则用得上嗅探时才包嗅探层：app_protocol 规则在前要包；没有这类规则、或前面已有规则确定命中，直接拨号。
func TestRoutedPlaneSniffsOnlyWhenRulesNeedIt(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	srv := newSniffUpstreamServer(t)
	addr := srv.ln.Addr().(*net.TCPAddr)
	dest := M.SocksaddrFrom(netip.MustParseAddr("127.0.0.1"), uint16(addr.Port))
	meta := route.Meta{IP: dest.Addr, Port: dest.Port, Network: "tcp", Protocol: "vless"}
	blockBT := core.Route{Matcher: map[string]any{"app_protocol": "bittorrent"}, OutboundTag: BlockTag}

	for _, c := range []struct {
		name   string
		routes []core.Route
	}{
		{"没有 app_protocol 规则", []core.Route{{Matcher: map[string]any{"port": 25}, OutboundTag: BlockTag}}},
		{"前一条规则已确定命中", []core.Route{{Matcher: map[string]any{"port": int(dest.Port)}, OutboundTag: DirectTag}, blockBT}},
	} {
		conn, err := sniffTestPlane(t, c.routes...).DialTCP(context.Background(), meta, dest)
		if err != nil {
			t.Fatalf("%s：%v", c.name, err)
		}
		if _, sniffing := conn.(*sniffConn); sniffing {
			t.Fatalf("%s：不该嗅探", c.name)
		}
		srv.accept(t) // 不等客户端发数据就拨了
		_ = conn.Close()
	}

	plane := sniffTestPlane(t, blockBT)
	// 嗅出 TLS：不命中 block，按原目标拨出，攒的字节原样送到
	conn, err := plane.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, sniffing := conn.(*sniffConn); !sniffing {
		t.Fatalf("有 app_protocol 规则应先嗅探，得到 %T", conn)
	}
	hello := sniffClientHello(t, "www.example.com")
	if _, err := conn.Write(hello); err != nil {
		t.Fatal(err)
	}
	up := srv.accept(t)
	if got := readFull(t, up, len(hello)); string(got) != string(hello) {
		t.Fatal("上游收到的不是原样的 ClientHello")
	}
	// 嗅出 BitTorrent：走 block，不拨号
	bt, err := plane.DialTCP(context.Background(), meta, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer bt.Close()
	handshake := append([]byte("\x13BitTorrent protocol"), make([]byte, 48)...)
	if _, err := bt.Write(handshake); err == nil {
		t.Fatal("BitTorrent 握手应被 block 拒绝")
	}
	_ = srv.ln.(*net.TCPListener).SetDeadline(time.Now().Add(200 * time.Millisecond))
	if c, err := srv.ln.Accept(); err == nil {
		_ = c.Close()
		t.Fatal("被 block 的连接拨到了上游")
	}
}

// UDP 会话的逐包复查要按嗅探后实际走的出站比。规则「quic → direct，其余 udp → block」：首包嗅出 quic 走 direct，
// 发往别处的包按未嗅探的元数据查是 block；若守卫仍拿首包未嗅探的 tag（也是 block）比，这些包会跟着 QUIC 会话出去。
func TestUDPRouteGuardFollowsSniffedRoute(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	pkts := sniffQUICInitials(t, "video.example.com")
	quicDirect := core.Route{Matcher: map[string]any{"app_protocol": "quic", "network": "udp"}, OutboundTag: DirectTag}
	udpBlock := core.Route{Matcher: map[string]any{"network": "udp"}, OutboundTag: BlockTag}
	other := M.ParseSocksaddr("198.51.100.20:443")

	for _, c := range []struct {
		name      string
		routes    []core.Route
		wantOther bool
	}{
		{"其余 udp 拦截", []core.Route{quicDirect, udpBlock}, false},
		{"其余照常直连", []core.Route{quicDirect}, true},
	} {
		plane := sniffTestPlane(t, c.routes...)
		dst := newSniffUDPTarget(t)
		first := M.SocksaddrFromNet(dst.target.LocalAddr())
		meta := route.Meta{IP: first.Addr, Port: first.Port, Network: "udp", Protocol: "hysteria2"}
		sp := newSniffPacketConn(context.Background(), meta, dst.listenFn)
		defer sp.Close()
		guard := newUDPRouteGuard(context.Background(), plane, meta, first)
		guard.follow(sp)

		if _, ok := guard.allows(other, nil); ok {
			t.Fatalf("%s：嗅探定下来之前发往别处的包应先丢", c.name)
		}
		if _, ok := guard.allows(first, nil); !ok {
			t.Fatalf("%s：首包目标应放行", c.name)
		}
		for _, p := range pkts[:2] { // WriteTo 下了结论另起 goroutine 建上游，不等
			if _, err := sp.WriteTo(p, dst.target.LocalAddr()); err != nil {
				t.Fatal(err)
			}
		}
		if m := dst.meta(t, time.Second); m.AppProtocol != "quic" {
			t.Fatalf("%s：没嗅出 quic：%+v", c.name, m)
		}
		if ok, why := waitFor(time.Second, func() (bool, string) { return sp.settledUpstream() != nil, "上游没定下来" }); !ok {
			t.Fatalf("%s：%s", c.name, why)
		}
		if _, got := guard.allows(other, nil); got != c.wantOther {
			t.Fatalf("%s：发往别处的包 allows=%v，期望 %v", c.name, got, c.wantOther)
		}
	}
}

// hy2 / TUIC 的 UDP 会话在上游是嗅探包装时照常收发：下行等嗅探定下来换成真上游收，上行定下来后换成真上游的批量发；
// 定下来之后发往别的允许目标的包照常送达。
func TestQUICUDPRelayThroughSniffedUpstream(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	for _, protocol := range []string{"hysteria2", "tuic"} {
		t.Run(protocol, func(t *testing.T) {
			echoA := hy2EchoUDP(t)
			echoB := hy2EchoUDP(t)
			plane := sniffTestPlane(t, core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag})
			pc := startRouteGuardInbound(t, protocol, plane)
			routeGuardRoundTrip(t, pc, echoA, "sniffed-a")
			routeGuardRoundTrip(t, pc, echoA, "sniffed-a-again")
			routeGuardRoundTrip(t, pc, echoB, "sniffed-b")
		})
	}
}

// SS 的 UDP 会话复查（routeAllows）同样按嗅探后实际走的出站比，规则与理由同 TestUDPRouteGuardFollowsSniffedRoute。
func TestShadowsocksUDPRouteFollowsSniffedRoute(t *testing.T) {
	withSniffTimeout(t, 5*time.Second)
	pkts := sniffQUICInitials(t, "video.example.com")
	plane := sniffTestPlane(t,
		core.Route{Matcher: map[string]any{"app_protocol": "quic", "network": "udp"}, OutboundTag: DirectTag},
		core.Route{Matcher: map[string]any{"network": "udp"}, OutboundTag: BlockTag})
	dst := newSniffUDPTarget(t)
	first := M.SocksaddrFromNet(dst.target.LocalAddr())
	hub := &ssUDPHub{udpPlane: plane, udpProto: "shadowsocks"}
	client := netip.MustParseAddrPort("192.0.2.7:40000")
	firstDest := vlessDestination{IP: first.Addr, Port: first.Port}
	meta := hub.udpRouteMeta(firstDest, client)
	sp := newSniffPacketConn(context.Background(), meta, dst.listenFn)
	defer sp.Close()
	s := &ssUDPSession{ctx: context.Background(), hub: hub, routedDest: first, routeSniff: sp}
	s.routeTag, _, s.routeOK = selectUDPRoute(s.ctx, plane, meta)
	s.client.Store(&client)
	other := vlessDestination{IP: netip.MustParseAddr("198.51.100.20"), Port: 443}

	if _, ok, _ := s.routeAllows(other, nil); ok {
		t.Fatal("嗅探定下来之前发往别处的包应先丢")
	}
	for _, p := range pkts[:2] {
		if _, err := sp.WriteTo(p, dst.target.LocalAddr()); err != nil {
			t.Fatal(err)
		}
	}
	if m := dst.meta(t, time.Second); m.AppProtocol != "quic" {
		t.Fatalf("没嗅出 quic：%+v", m)
	}
	if ok, why := waitFor(time.Second, func() (bool, string) { return sp.settledUpstream() != nil, "上游没定下来" }); !ok {
		t.Fatal(why)
	}
	if _, ok, _ := s.routeAllows(firstDest, nil); !ok {
		t.Fatal("首包目标应放行")
	}
	if _, ok, _ := s.routeAllows(other, nil); ok {
		t.Fatal("会话走 direct、发往别处按规则是 block，不该放行")
	}
}
