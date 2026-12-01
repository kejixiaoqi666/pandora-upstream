package kernel

// hy2 / TUIC 的 UDP 会话按目标逐包复查路由（对应上游 GHSA-vgrc-hq28-p3xp）：首包放行之后，
// 同一会话里发往被 block 目标的包也必须被拦，不能跟着首包的上游发出去。

import (
	"context"
	"crypto/tls"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/gofrs/uuid/v5"
	hy2 "github.com/sagernet/sing-quic/hysteria2"
	tuic "github.com/sagernet/sing-quic/tuic"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
)

// startRouteGuardInbound 起一个 hy2 或 TUIC 入站，数据面用按端口报 block 的 ssRoutePlane，
// 返回客户端的 UDP 会话。
func startRouteGuardInbound(t *testing.T, protocol string, plane DataPlane) net.PacketConn {
	t.Helper()
	certPath, keyPath := testXHTTPServerCertFiles(t)
	port := reserveTCPAndUDPPort(t)
	const userID = "6a1f3c2e-8b4d-4e5f-9a7b-0c1d2e3f4a5b"
	raw := map[string]any{"cert_path": certPath, "key_path": keyPath}
	if protocol == "tuic" {
		raw["network"] = "udp"
	}
	spec := InboundSpec{Config: core.InboundConfig{Protocol: protocol, Listen: "127.0.0.1", Port: port, Raw: raw}}
	var adapter Adapter
	var err error
	if protocol == "tuic" {
		adapter, err = newTUICAdapter(spec)
	} else {
		adapter, err = newHysteria2Adapter(spec)
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := adapter.Start(ctx, spec, AdapterHooks{DataPlane: plane}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
	if err := adapter.AddUsers([]core.User{{ID: 8861, UUID: userID}}); err != nil {
		t.Fatal(err)
	}
	direct := outbound.NewDirect("test", outbound.StrategyPreferIPv4, nil)
	server := M.ParseSocksaddr("127.0.0.1:" + strconv.Itoa(port))
	tlsConfig := &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS13, ServerName: "localhost"}
	var pc net.PacketConn
	if protocol == "tuic" {
		tlsConfig.NextProtos = []string{"h3"}
		client, err := tuic.NewClient(tuic.ClientOptions{
			Context: ctx, Dialer: direct, ServerAddress: server,
			TLSConfig: &hysteria2TLSConfig{std: tlsConfig},
			UUID:      [16]byte(uuid.Must(uuid.FromString(userID))), Password: userID,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.CloseWithError(nil) })
		pc, err = client.ListenPacket(ctx)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		client, err := hy2.NewClient(hy2.ClientOptions{
			Context: ctx, Dialer: direct, ServerAddress: server, Password: userID,
			TLSConfig: &hysteria2TLSConfig{std: tlsConfig},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.CloseWithError(nil) })
		pc, err = client.ListenPacket(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = pc.Close() })
	return pc
}

// routeGuardRoundTrip 经会话发一包到 echo，等回声。
func routeGuardRoundTrip(t *testing.T, pc net.PacketConn, echo net.Addr, payload string) {
	t.Helper()
	if _, err := pc.WriteTo([]byte(payload), echo); err != nil {
		t.Fatal(err)
	}
	_ = pc.SetReadDeadline(time.Now().Add(3 * time.Second))
	buf := make([]byte, 256)
	for {
		n, _, err := pc.ReadFrom(buf)
		if err != nil {
			t.Fatalf("等 %q 的回声：%v", payload, err)
		}
		if string(buf[:n]) == payload {
			return
		}
	}
}

func TestQUICUDPRouteCheckedPerDestination(t *testing.T) {
	for _, protocol := range []string{"hysteria2", "tuic"} {
		t.Run(protocol, func(t *testing.T) {
			echoA := hy2EchoUDP(t)
			echoB := hy2EchoUDP(t)
			blockedSink, blockedCount := startSSRouteSink(t)
			plane := &ssRoutePlane{blocked: map[uint16]bool{uint16(blockedSink.Port): true}}
			pc := startRouteGuardInbound(t, protocol, plane)

			routeGuardRoundTrip(t, pc, echoA, "route-a")
			listens := len(plane.ListenedTargets())
			for i := 0; i < 5; i++ {
				if _, err := pc.WriteTo([]byte("blocked"), blockedSink); err != nil {
					t.Fatal(err)
				}
			}
			// 被拦的包之后同一会话照常可用，发往允许的新目标也照常送达；
			// 回声回来时前面的 5 包早已过了上行。
			routeGuardRoundTrip(t, pc, echoA, "route-a-again")
			routeGuardRoundTrip(t, pc, echoB, "route-b")
			time.Sleep(200 * time.Millisecond)
			if got := blockedCount(); got != 0 {
				t.Fatalf("被 block 的目标收到 %d 包，期望 0", got)
			}
			if got := len(plane.ListenedTargets()); got != listens {
				t.Fatalf("ListenUDP 次数 %d → %d，换目标不应另建上游", listens, got)
			}
		})
	}
}

// 守卫本身：同一目标只查一次；数据面不能查询时放行；首包目标不复查。
func TestUDPRouteGuardAllows(t *testing.T) {
	plane := &countingRoutePlane{ssRoutePlane: ssRoutePlane{blocked: map[uint16]bool{9: true}}}
	first := M.ParseSocksaddr("192.0.2.1:53")
	g := newUDPRouteGuard(context.Background(), plane, route.Meta{Network: "udp", Protocol: "hysteria2", Domain: first.Fqdn, IP: first.Addr, Port: first.Port}, first)
	if !g.ok || g.tag != DirectTag || plane.calls != 1 {
		t.Fatalf("初始 tag=%q ok=%v calls=%d", g.tag, g.ok, plane.calls)
	}
	if !guardAllows(g, first) || plane.calls != 1 {
		t.Fatalf("首包目标不该复查，calls=%d", plane.calls)
	}
	if guardAllows(g, M.ParseSocksaddr("192.0.2.2:9")) {
		t.Fatal("block 目标被放行")
	}
	other := M.ParseSocksaddr("example.test:443")
	for i := 0; i < 3; i++ {
		if !guardAllows(g, other) {
			t.Fatal("允许的域名目标被拦")
		}
	}
	if plane.calls != 3 {
		t.Fatalf("同一目标连续发包只该查一次，calls=%d", plane.calls)
	}
	if plane.lastMeta.Domain != "example.test" || plane.lastMeta.Port != 443 || plane.lastMeta.Protocol != "hysteria2" {
		t.Fatalf("复查的 meta=%+v，应带新目标的域名与端口、保留会话字段", plane.lastMeta)
	}

	var nilGuard *udpRouteGuard
	if !guardAllows(nilGuard, M.ParseSocksaddr("192.0.2.2:9")) {
		t.Fatal("nil 守卫应放行")
	}
	open := newUDPRouteGuard(context.Background(), &udpRelayTestPlane{}, route.Meta{}, M.Socksaddr{})
	if !guardAllows(open, M.ParseSocksaddr("192.0.2.2:9")) {
		t.Fatal("数据面不能查询时应放行")
	}
}

type countingRoutePlane struct {
	ssRoutePlane
	calls    int
	lastMeta route.Meta
}

func (p *countingRoutePlane) SelectRoute(ctx context.Context, meta route.Meta) (string, *outbound.Routed, bool) {
	p.calls++
	p.lastMeta = meta
	return p.ssRoutePlane.SelectRoute(ctx, meta)
}

// guardAllows 只看 allows 放不放行。
func guardAllows(g *udpRouteGuard, destination M.Socksaddr) bool {
	_, ok := g.allows(destination, nil)
	return ok
}
