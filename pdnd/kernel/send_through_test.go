package kernel

import (
	"context"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// 代理类出站带 send_through：经真 Runtime 拨一次，上游（这里是 http 代理）看到的对端是绑定的源 IP；
// 没带的同类出站仍由系统选源地址（127.0.0.1），证明 127.0.0.2 来自绑定。
func TestRuntimeProxySendThroughBindsUpstream(t *testing.T) {
	bound, plain := newGroupTestProxy(t, "bound"), newGroupTestProxy(t, "plain")
	ob := bound.outbound()
	ob.Settings[outbound.SendThroughKey] = "127.0.0.2"
	r, err := Build(&core.Routing{
		Final:     "bound",
		Outbounds: []core.Outbound{ob, plain.outbound()},
		Routes:    []core.Route{{Matcher: map[string]any{"domain": []any{"plain.test"}}, OutboundTag: "plain"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for host, p := range map[string]*groupTestProxy{"site.test": bound, "plain.test": plain} {
		conn, err := r.DialTCP(context.Background(), route.Meta{UserID: 1, Network: "tcp", Domain: host}, M.ParseSocksaddrHostPort(host, 80))
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
		if b, _ := io.ReadAll(conn); string(b) != p.name {
			t.Fatalf("%s 应走 %s，走了 %q", host, p.name, b)
		}
		_ = conn.Close()
	}
	if _, ok := bound.sources.Load("127.0.0.2"); !ok {
		t.Fatal("带 send_through 的出站连上游应从 127.0.0.2 发出")
	}
	if _, ok := bound.sources.Load("127.0.0.1"); ok {
		t.Fatal("带 send_through 的出站不该再从 127.0.0.1 发出")
	}
	if _, ok := plain.sources.Load("127.0.0.1"); !ok {
		t.Fatal("对照：没带 send_through 的出站应由系统选 127.0.0.1")
	}
}

// send_through 只由 kernel 读：交给代理出站构造的 settings 里没有这个键（fless、fraw 严格解析，认不出会拒），
// 原配置不被改；direct 自己读这个键，原样交下去；值不合法时整份路由构建失败。
func TestUpstreamDialerStripsSendThrough(t *testing.T) {
	shared := outbound.NewDirect("direct", "", nil)
	orig := map[string]any{"server": "192.0.2.1", "server_port": 8080, outbound.SendThroughKey: "192.0.2.10"}
	dialer, settings, err := upstreamDialer(core.Outbound{Tag: "p", Type: "http", Settings: orig}, shared)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := settings[outbound.SendThroughKey]; ok || len(settings) != 2 {
		t.Fatalf("交给出站的 settings 应去掉 send_through：%v", settings)
	}
	if _, ok := orig[outbound.SendThroughKey]; !ok {
		t.Fatal("不能改调用方的配置")
	}
	if dialer == outbound.Dialer(shared) {
		t.Fatal("带 send_through 应另建绑定源 IP 的拨号器")
	}
	// 空值：不绑，但键照样去掉
	_, settings, err = upstreamDialer(core.Outbound{Tag: "p", Type: "http", Settings: map[string]any{outbound.SendThroughKey: ""}}, shared)
	if _, ok := settings[outbound.SendThroughKey]; err != nil || ok {
		t.Fatalf("空 send_through 应去掉键且不报错：%v %v", settings, err)
	}
	ds := map[string]any{outbound.SendThroughKey: "192.0.2.10"}
	if dialer, settings, _ := upstreamDialer(core.Outbound{Tag: "d", Type: "direct", Settings: ds}, shared); dialer != outbound.Dialer(shared) || settings[outbound.SendThroughKey] != "192.0.2.10" {
		t.Fatal("direct 出站的 send_through 应原样交给它自己")
	}
	if _, err := Build(&core.Routing{Outbounds: []core.Outbound{{Tag: "p", Type: "http",
		Settings: map[string]any{"server": "192.0.2.1", "server_port": 8080, outbound.SendThroughKey: "0.0.0.0"}}}}); err == nil {
		t.Fatal("send_through 是通配地址时整份路由应构建失败")
	}
}

// 绑了源 IP 的直连 socket 只能发同族地址：UoT 与按包路由解析域名时要挑这一族（系统解析的先后不由我们定，
// 所以用 IPv4 排第一的结果钉住 IPv6 socket 的分支）
func TestPickUDPAddrForBoundSocket(t *testing.T) {
	v4, v6 := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::1")
	cases := []struct {
		name  string
		local net.Addr
		addrs []netip.Addr
		want  netip.Addr
		bad   bool
	}{
		{"没有本地地址取第一个", nil, []netip.Addr{v6, v4}, v6, false},
		{"IPv6 通配（双栈）取第一个", &net.UDPAddr{IP: net.IPv6unspecified}, []netip.Addr{v4, v6}, v4, false},
		{"IPv4 socket 挑 IPv4", &net.UDPAddr{IP: net.ParseIP("198.51.100.7")}, []netip.Addr{v6, v4}, v4, false},
		{"绑 IPv6 源 IP 挑 IPv6", &net.UDPAddr{IP: net.ParseIP("2001:db8::7")}, []netip.Addr{v4, v6}, v6, false},
		{"绑 IPv6 源 IP、只有 IPv4 报错", &net.UDPAddr{IP: net.ParseIP("2001:db8::7")}, []netip.Addr{v4}, netip.Addr{}, true},
		{"IPv4 socket、只有 IPv6 报错", &net.UDPAddr{IP: net.ParseIP("198.51.100.7")}, []netip.Addr{v6}, netip.Addr{}, true},
	}
	for _, c := range cases {
		got, err := pickUDPAddrFor(c.local, c.addrs)
		if (err != nil) != c.bad || got != c.want {
			t.Errorf("%s: got %v err %v", c.name, got, err)
		}
	}
}

// udpSourceSink 是回环上的 UDP 上游：记下第一个包的源 IP。
func udpSourceSink(t *testing.T) (*net.UDPConn, func() string) {
	t.Helper()
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	return pc, func() string {
		_ = pc.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 2048)
		_, from, err := pc.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("上游没收到 UDP 包：%v", err)
		}
		return from.IP.String()
	}
}

// socksAssociateServer 是只认 UDP ASSOCIATE 的 SOCKS5 控制端：回复中继地址 relay，控制连接留着直到对端关。
func socksAssociateServer(t *testing.T, relay *net.UDPAddr) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				greeting := make([]byte, 3)
				if _, err := io.ReadFull(c, greeting); err != nil {
					return
				}
				_, _ = c.Write([]byte{5, 0})
				head := make([]byte, 4)
				if _, err := io.ReadFull(c, head); err != nil || head[1] != 3 {
					return
				}
				skip := map[byte]int64{1: 4 + 2, 4: 16 + 2}[head[3]]
				if head[3] == 3 {
					n := []byte{0}
					if _, err := io.ReadFull(c, n); err != nil {
						return
					}
					skip = int64(n[0]) + 2
				}
				if _, err := io.CopyN(io.Discard, c, skip); err != nil {
					return
				}
				ip := relay.IP.To4()
				_, _ = c.Write([]byte{5, 0, 0, 1, ip[0], ip[1], ip[2], ip[3], byte(relay.Port >> 8), byte(relay.Port)})
				_, _ = io.Copy(io.Discard, c)
			}()
		}
	}()
	return ln.Addr().String()
}

// 代理类出站带 send_through 时，UDP 上游的 socket 也从源 IP 发：Shadowsocks 直接发给服务器，SOCKS5 发给 ASSOCIATE
// 回的中继。各带一个没设 send_through 的对照（系统选 127.0.0.1）。
func TestRuntimeProxySendThroughBindsUDPUpstream(t *testing.T) {
	ssOut := func(tag string, sink *net.UDPConn) core.Outbound {
		return core.Outbound{Tag: tag, Type: "shadowsocks", Settings: map[string]any{"server": "127.0.0.1",
			"server_port": sink.LocalAddr().(*net.UDPAddr).Port, "method": "aes-128-gcm", "password": "test-password"}}
	}
	socksOut := func(tag string, sink *net.UDPConn) core.Outbound {
		host, port, _ := net.SplitHostPort(socksAssociateServer(t, sink.LocalAddr().(*net.UDPAddr)))
		return core.Outbound{Tag: tag, Type: "socks", Settings: map[string]any{"server": host, "server_port": port}}
	}
	for name, build := range map[string]func(string, *net.UDPConn) core.Outbound{"shadowsocks": ssOut, "socks": socksOut} {
		t.Run(name, func(t *testing.T) {
			for _, c := range []struct{ source, want string }{{"127.0.0.2", "127.0.0.2"}, {"", "127.0.0.1"}} {
				sink, firstSource := udpSourceSink(t)
				ob := build("up", sink)
				if c.source != "" {
					ob.Settings[outbound.SendThroughKey] = c.source
				}
				r, err := Build(&core.Routing{Final: "up", Outbounds: []core.Outbound{ob}})
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				dest := M.ParseSocksaddrHostPort("198.51.100.53", 53)
				pc, err := r.ListenUDP(ctx, route.Meta{UserID: 1, Network: "udp"}, dest)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := pc.WriteTo([]byte("ping"), dest.UDPAddr()); err != nil {
					t.Fatal(err)
				}
				if got := firstSource(); got != c.want {
					t.Fatalf("send_through=%q：UDP 上游看到的源 IP 是 %s，应为 %s", c.source, got, c.want)
				}
				_ = pc.Close()
				cancel()
				_ = r.Close()
			}
		})
	}
}
