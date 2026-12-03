package kernel

// 嗅探包装补记上行（sniff_packet.go 文件头「计费」）经真实入站：每个按 WriteTo 返回值计上行的协议都要登记
// billUplink，不然会话开头攒下、排队后才发出的包不计费（#117 复审应改）。

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"
	"golang.org/x/time/rate"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
)

// 一条拦 QUIC 的 app_protocol 规则让每个 UDP 会话都经嗅探包装；发 20 个包，用户计到的上行要正好等于回显收到的
// 字节（每个包的负载都计上，且只计一次）。去掉任一协议的 billUplink，那一格就少计会话开头排队的包。
func TestSniffedUDPUplinkIsBilledPerProtocol(t *testing.T) {
	echo, err := net.ListenPacket("udp", ":0") // 双栈：localhost 解析出哪一族都收得到
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close() })
	var received atomic.Int64
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := echo.ReadFrom(buf)
			if err != nil {
				return
			}
			received.Add(int64(n))
			_, _ = echo.WriteTo(buf[:n], from)
		}
	}()
	target := M.Socksaddr{Fqdn: "localhost", Port: uint16(echo.LocalAddr().(*net.UDPAddr).Port)}
	quicRaw := func(t *testing.T) map[string]any { return deviceWiringTLSRaw(map[string]any{"network": "udp"})(t) }
	quic := func(t *testing.T, proto string, inPort int, user core.User) udpClient {
		return quicClientPacketConn(t, proto, inPort, user)
	}
	protos := []struct {
		name string
		raw  func(t *testing.T) map[string]any
		open func(t *testing.T, proto string, inPort int, user core.User) udpClient
	}{
		{"hysteria2", quicRaw, quic},
		{"tuic", quicRaw, quic},
		{"trojan", noRaw, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return trojanUDPClient(t, inPort, user, target)
		}},
		{"vless", func(*testing.T) map[string]any { return map[string]any{"network": "tcp"} }, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return vlessUDPClient(t, inPort, user, target)
		}},
		{"shadowsocks", func(*testing.T) map[string]any { return map[string]any{"method": "aes-128-gcm"} }, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return ssUDPClient(t, inPort, user)
		}},
		{"juicity", juicityFamilyRaw, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return juicityUDPClient(t, inPort, user, target)
		}},
	}
	for _, proto := range protos {
		t.Run(proto.name, func(t *testing.T) {
			user := core.User{ID: 7313, UUID: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7413"}
			routing := &core.Routing{Final: "d",
				Outbounds: []core.Outbound{{Tag: "d", Type: "direct", Settings: map[string]any{"domain_strategy": outbound.StrategyPreferIPv4}}},
				Routes:    []core.Route{{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag}}}
			c, inPort, tag := startLifecycleCore(t, lifecycleProto{name: proto.name, raw: proto.raw(t), routing: routing}, []core.User{user})
			pc := proto.open(t, proto.name, inPort, user)
			received.Store(0)
			payload := make([]byte, 100)
			for range 20 {
				_, _ = pc.WriteTo(payload, target)
				time.Sleep(time.Millisecond)
			}
			var upload int64
			ok, why := waitFor(3*time.Second, func() (bool, string) {
				tr, _ := c.GetTraffic(tag)
				for _, u := range tr {
					upload += u.Upload
				}
				got := received.Load()
				return got > 0 && upload == got, fmt.Sprintf("用户计上行 %d 字节，回显收到 %d 字节", upload, got)
			})
			if !ok {
				t.Fatal(why)
			}
		})
	}
}

// UoT 一族（UoT、sing-mux、VLESS mux）经 uotRoutedPacketConn 建上游：调用方把补记回调放在 uotUDPLimits.bill 里，
// 路由连接对每个目标建上游时登记。按 WriteTo 返回值计的加上补记，等于回显收到的字节。
func TestUOTSniffedUplinkIsBilled(t *testing.T) {
	allowLoopbackTargets(t)
	echo := startUDPWiringEcho(t)
	var billed atomic.Int64
	plane := sniffTestPlane(t, core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag})
	c := newUOTRoutedPacketConn(context.Background(), plane, route.Meta{Network: "udp", Protocol: "anytls", UserID: 7}, uotUDPLimits{
		bill: func(n int64) { billed.Add(n) },
	})
	defer c.Close()
	var returned int64
	for i := range 20 {
		n, _ := c.WriteTo([]byte{byte(i), 1, 2, 3}, echo.addr())
		returned += int64(n)
		time.Sleep(time.Millisecond) // 不一下子塞满排队上限（超出的会被丢、不计费，那是另一个用例）
	}
	if ok, why := waitFor(2*time.Second, func() (bool, string) {
		got := returned + billed.Load()
		return got == 80, fmt.Sprintf("计费 %d 字节（返回 %d、补记 %d），发出 80 字节", got, returned, billed.Load())
	}); !ok {
		t.Fatal(why)
	}
}

// SS 的 writeUplink 先限速、再判路由：用户限速打满时，发往新目标的 QUIC Initial 在限速那里就丢，不进判路由（判路由
// 要做一次单包 QUIC 嗅探，约 6µs，在全入站共用的读循环里白付）。看丢包原因：只涨 rate、不涨 route。
func TestShadowsocksUDPRateLimitBeforeRouteSniff(t *testing.T) {
	pkts := sniffQUICInitials(t, "video.example.com")
	plane := sniffPolicyPlane(t, core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag})
	sink, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	first := M.SocksaddrFromNet(sink.LocalAddr())
	hub := &ssUDPHub{udpPlane: plane, udpProto: "shadowsocks"}
	s := &ssUDPSession{hub: hub, upstream: sink, routeOK: true, routeTag: DirectTag,
		routedDest: ssUDPTarget(vlessDestination{IP: first.Addr, Port: first.Port}),
		limiter:    rate.NewLimiter(1, 1)} // 桶只有 1 字节：哪个包都放不过
	client := netip.MustParseAddrPort("192.0.2.7:5000")
	s.client.Store(&client)
	other := vlessDestination{IP: netip.MustParseAddr("198.51.100.30"), Port: 443}
	if n, _ := s.writeUplink(other, pkts[0]); n != 0 {
		t.Fatalf("超速的包发出了 %d 字节", n)
	}
	if rate, route := hub.udpDrops.rate.Load(), hub.udpDrops.route.Load(); rate != 1 || route != 0 {
		t.Fatalf("丢包原因 rate=%d route=%d，期望先限速（rate=1、route=0）", rate, route)
	}
}
