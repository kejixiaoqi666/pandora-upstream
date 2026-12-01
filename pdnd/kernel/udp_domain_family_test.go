package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gofrsuuid "github.com/gofrs/uuid/v5"
	"github.com/google/uuid"
	hy2 "github.com/sagernet/sing-quic/hysteria2"
	tuic "github.com/sagernet/sing-quic/tuic"
	SS "github.com/sagernet/sing-shadowsocks2"
	vmessref "github.com/sagernet/sing-vmess"
	M "github.com/sagernet/sing/common/metadata"
	"github.com/sagernet/sing/protocol/socks"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
)

// familyResolver 是假的系统解析：按 network（ip / ip4 / ip6）过滤，保留给定的顺序。
type familyResolver map[string][]netip.Addr

func (r familyResolver) LookupNetIP(_ context.Context, network, host string) ([]netip.Addr, error) {
	var out []netip.Addr
	for _, a := range r[host] {
		if is4 := a.Unmap().Is4(); network == "ip" || (network == "ip4") == is4 {
			out = append(out, a)
		}
	}
	return out, nil
}

// UDP 的域名目标按直连出站的 domain_strategy 挑地址，与 TCP 同口径，并且挑到的地址本机 socket 发得出去：
// 经真实的 outbound.Set 与 Direct（假解析器），每格都真的 WriteTo 一次。上游先按首个目标建（first），再解析
// target：hy2、TUIC 一个会话共用一个上游，首包是 IP、后面的包是域名时，socket 的族由首包定。每格另套一层
// 节点总带宽（入站配了 bandwidth_limit_mbps 时 routedDataPlane 给上游套的 limitUDP）再跑一遍：包装要把
// 解析策略转交出来，不然配了总带宽的入站退回系统解析。
func TestResolveUDPAddrFollowsDomainStrategy(t *testing.T) {
	allowLoopbackTargets(t)
	if pc, err := net.ListenPacket("udp6", "[::1]:0"); err != nil {
		t.Skip("本机没有 IPv6 回环")
	} else {
		_ = pc.Close()
	}
	v4, v6 := netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")
	r := familyResolver{"both.test": {v6, v4}, "v4.test": {v4}, "v6.test": {v6}}
	domain := func(host string) M.Socksaddr { return M.Socksaddr{Fqdn: host, Port: 9} }
	cases := []struct {
		strategy string
		first    M.Socksaddr // 建上游时的目标
		target   string
		want     netip.Addr // 无效表示应报错
	}{
		{outbound.StrategyPreferIPv4, domain("both.test"), "both.test", v4},
		{outbound.StrategyPreferIPv4, domain("v6.test"), "v6.test", v6}, // 只有 AAAA：回落 IPv6，同 TCP
		{outbound.StrategyPreferIPv6, domain("both.test"), "both.test", v6},
		{outbound.StrategyPreferIPv6, domain("v4.test"), "v4.test", v4},
		{outbound.StrategyIPv4Only, domain("both.test"), "both.test", v4},
		{outbound.StrategyIPv4Only, domain("v6.test"), "v6.test", netip.Addr{}},
		{outbound.StrategyIPv6Only, domain("both.test"), "both.test", v6},
		{outbound.StrategyIPv6Only, domain("v4.test"), "v4.test", netip.Addr{}},
		// 上游是首包 IPv4 定的 udp4：prefer_ipv6 排在前面的 ::1 发不出去，挑 IPv4。
		{outbound.StrategyPreferIPv6, M.ParseSocksaddrHostPort("127.0.0.1", 9), "both.test", v4},
		// 镜像：首包是 IPv6 字面量时上游绑双栈，prefer_ipv4 挑到的 IPv4 照样发得出去（绑 udp6 时是 V6ONLY，发不出去）。
		{outbound.StrategyPreferIPv4, M.ParseSocksaddrHostPort("::1", 9), "both.test", v4},
	}
	bw := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("100")}})
	for _, tc := range cases {
		for _, limited := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%s/%s/限速=%v", tc.strategy, tc.first, tc.target, limited), func(t *testing.T) {
				set := outbound.NewSet()
				t.Cleanup(func() { _ = set.Close() })
				if errs := set.Replace(map[string]outbound.Outbound{"d": outbound.NewDirect("d", tc.strategy, r)}); len(errs) > 0 {
					t.Fatal(errs)
				}
				upstream, err := set.ListenUDP(context.Background(), "d", tc.first)
				if err != nil {
					t.Fatal(err)
				}
				defer upstream.Close()
				if limited {
					upstream = limitUDP(upstream, bw)
				}
				addr, err := resolveUDPAddr(context.Background(), upstream, domain(tc.target))
				if !tc.want.IsValid() {
					if err == nil {
						t.Fatalf("应报错，得到 %v", addr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if got := addr.(*net.UDPAddr).AddrPort().Addr().Unmap(); got != tc.want {
					t.Fatalf("挑了 %v，期望 %v", got, tc.want)
				}
				if _, err := upstream.WriteTo([]byte("x"), addr); err != nil {
					t.Fatalf("上游 %v 发不出去：%v", upstream.LocalAddr(), err)
				}
			})
		}
	}
}

// 中转出站的 UDP 域名目标原样交给远端，不在本机解析，与 TCP 一个口径：经真实的 outbound.Set 租一个 SS 出站的
// UDP（再套一层节点总带宽跑一遍），目标是本机解析不了、只有远端解析得了的域名。假的 SS 服务端把收到的密文原样
// 回送：经典 AEAD 的 UDP 包两个方向同一种格式（目标地址 + 负载），出站读回来解出的地址就是它发出去时写进包里的
// 目标。改前中转也在本机按系统解析：这个域名直接报错发不出去；解析得了的（如 localhost）则交出去的是本机挑的 IP。
// 再套一层按需嗅探的包装跑一遍：出站要等嗅探完才建，包装建好上游后要按中转的口径把域名原样交出去。
func TestResolveUDPAddrRelayKeepsDomain(t *testing.T) {
	server, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := server.ReadFrom(buf)
			if err != nil {
				return
			}
			_, _ = server.WriteTo(buf[:n], from)
		}
	}()
	settings := map[string]any{
		"server": "127.0.0.1", "server_port": float64(server.LocalAddr().(*net.UDPAddr).Port),
		"method": "aes-128-gcm", "password": "relay-keeps-domain",
	}
	out, err := outbound.New(outbound.Options{Tag: "relay", Type: "shadowsocks", Settings: settings, Dialer: outbound.NewDirect("relay-dialer", outbound.StrategyPreferIPv4, nil)})
	if err != nil {
		t.Fatal(err)
	}
	set := outbound.NewSet()
	t.Cleanup(func() { _ = set.Close() })
	if errs := set.Replace(map[string]outbound.Outbound{"relay": out}); len(errs) > 0 {
		t.Fatal(errs)
	}
	dest := M.Socksaddr{Fqdn: "only-remote.test", Port: 5353}
	bw := newNodeBandwidth(&core.InboundConfig{Raw: map[string]any{"bandwidth_limit_mbps": json.Number("100")}})
	for _, wrap := range []string{"无", "限速", "嗅探"} {
		t.Run("包装="+wrap, func(t *testing.T) {
			listen := func(ctx context.Context, _ route.Meta) (net.PacketConn, error) {
				return set.ListenUDP(ctx, "relay", dest)
			}
			var upstream net.PacketConn
			var err error
			switch wrap {
			case "嗅探":
				upstream = newSniffPacketConn(context.Background(), sniffUDPMeta(), func(ctx context.Context, m route.Meta) (net.PacketConn, *outbound.Routed, error) {
					pc, err := listen(ctx, m)
					return pc, nil, err
				})
			default:
				if upstream, err = listen(context.Background(), route.Meta{}); err != nil {
					t.Fatal(err)
				}
				if wrap == "限速" {
					upstream = limitUDP(upstream, bw)
				}
			}
			defer upstream.Close()
			addr, err := resolveUDPAddr(context.Background(), upstream, dest)
			if err != nil {
				t.Fatalf("中转出站的域名目标不该在本机解析：%v", err)
			}
			if _, err := upstream.WriteTo([]byte("x"), addr); err != nil {
				t.Fatal(err)
			}
			_ = upstream.SetReadDeadline(time.Now().Add(3 * time.Second))
			buf := make([]byte, 2048)
			n, from, err := upstream.ReadFrom(buf)
			if err != nil {
				t.Fatal(err)
			}
			if string(buf[:n]) != "x" || from.String() != dest.String() {
				t.Fatalf("交给远端的是 %v（负载 %q），期望域名 %v", from, buf[:n], dest)
			}
		})
	}
}

// 经真实 NativeCore 与各协议的客户端：UDP 发往 localhost（/etc/hosts 里 127.0.0.1 与 ::1 都有），按直连出站的
// domain_strategy 从对应的族送到回显，回显报它看到的来源族。改前 hy2、TUIC 解析时不看上游 socket 也不看策略，取
// 系统解析的第一个（常是 ::1）：prefer_ipv4、ipv4_only 下 udp4 socket 写不出去，包悄悄丢掉；SOCKS5、VMess（含
// XUDP）用 net.ResolveUDPAddr，总是先 IPv4：prefer_ipv6、ipv6_only 照样走 IPv4。Trojan、VLESS、SS、Juicity 这几格
// 守的是「解析时传上游」：传 nil 就退回系统解析取第一个，与上游 socket 的族、出站的策略都对不上。
// 每格另加一条「拦 QUIC」的应用层协议规则再跑一遍：这时上游是嗅探包装（sniff_packet.go），出站要等嗅探完才选，
// 包装得在真上游上按出站解析。改前解析落在包装上、退回系统解析取第一个，prefer / only 都不管用。
func TestUDPDomainFollowsDomainStrategy(t *testing.T) {
	port := familyEchoUDP(t)
	strategies := map[string]string{
		outbound.StrategyPreferIPv4: "4", outbound.StrategyIPv4Only: "4",
		outbound.StrategyPreferIPv6: "6", outbound.StrategyIPv6Only: "6",
	}
	target := M.Socksaddr{Fqdn: "localhost", Port: port}
	for _, proto := range udpFamilyProtos(target) {
		for strategy, want := range strategies {
			for _, sniffing := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/嗅探=%v", proto.name, strategy, sniffing), func(t *testing.T) {
					user := core.User{ID: 7311, UUID: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7411"}
					routing := &core.Routing{Final: "d", Outbounds: []core.Outbound{{Tag: "d", Type: "direct", Settings: map[string]any{"domain_strategy": strategy}}}}
					if sniffing {
						routing.Routes = []core.Route{{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag}}
					}
					_, inPort, _ := startLifecycleCore(t, lifecycleProto{name: proto.inbound, raw: proto.raw(t), routing: routing}, []core.User{user})
					pc := proto.open(t, proto.inbound, inPort, user)
					// 第二包在上游定下来以后发：嗅探时这包走的是调用方缓存着的目标（嗅探期间解析出的原样域名）。
					// 它只发一次、多等一会儿：发坏了上行会收尾，重发会建一个新会话、把问题盖过去；回环不丢包。
					for i, payload := range []string{"x", "y"} {
						attempts, wait := 3, time.Second // 首包：UDP 丢一个包重发
						if i > 0 {
							attempts, wait = 1, 3*time.Second
						}
						var got string
						for range attempts {
							_, _ = pc.WriteTo([]byte(payload), target)
							_ = pc.SetReadDeadline(time.Now().Add(wait))
							buf := make([]byte, 2048) // SOCKS5 的 IPv6 包头、VMess 的分块都比回显本身长
							if n, _, err := pc.ReadFrom(buf); err == nil {
								got = string(buf[:n])
								break
							}
						}
						if got != payload+want {
							t.Fatalf("回显 %q，期望 %q（从 IPv%s 送到）", got, payload+want, want)
						}
					}
				})
			}
		}
	}
}

// familyEchoUDP 起一个双栈 UDP 回显（同一个端口收两族），回显后面补上来包的地址族 "4" / "6"；返回端口。localhost
// 解析不出 IPv4 与 IPv6 各一个时跳过。
func familyEchoUDP(t *testing.T) uint16 {
	t.Helper()
	if addrs, _ := net.DefaultResolver.LookupNetIP(context.Background(), "ip", "localhost"); len(addrs) < 2 {
		t.Skipf("localhost 只解析出 %v，需要 IPv4 与 IPv6 各一个", addrs)
	}
	echo, err := net.ListenPacket("udp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close() })
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := echo.ReadFrom(buf)
			if err != nil {
				return
			}
			family := "6"
			if from.(*net.UDPAddr).IP.To4() != nil {
				family = "4"
			}
			_, _ = echo.WriteTo(append(buf[:n:n], family...), from)
		}
	}()
	return uint16(echo.LocalAddr().(*net.UDPAddr).Port)
}

// familyEcho 发 "x" 到 target，返回收到的回显（"x4" / "x6"）；最多发 tries 次（UDP 丢一个包重发），都没收到返回空。
func familyEcho(pc udpClient, target M.Socksaddr, tries int) string {
	for range tries {
		_, _ = pc.WriteTo([]byte("x"), target)
		_ = pc.SetReadDeadline(time.Now().Add(time.Second))
		buf := make([]byte, 2048) // SOCKS5 的 IPv6 包头、VMess 的分块都比回显本身长
		if n, _, err := pc.ReadFrom(buf); err == nil {
			return string(buf[:n])
		}
	}
	return ""
}

// udpFamilyProto 是一种经 NativeCore 发 UDP 的入站与它的真实客户端。
type udpFamilyProto struct {
	name, inbound string
	raw           func(t *testing.T) map[string]any
	open          func(t *testing.T, proto string, inPort int, user core.User) udpClient
}

// udpFamilyProtos 是全部走 resolveUDPAddr 的 UDP 路径；流式封装的协议（Trojan、VLESS、Juicity）与 VMess 在建会话时
// 就定了目标 target。
func udpFamilyProtos(target M.Socksaddr) []udpFamilyProto {
	quicRaw := func(t *testing.T) map[string]any { return deviceWiringTLSRaw(map[string]any{"network": "udp"})(t) }
	quic := func(t *testing.T, proto string, inPort int, user core.User) udpClient {
		return quicClientPacketConn(t, proto, inPort, user)
	}
	return []udpFamilyProto{
		{"hysteria2", "hysteria2", quicRaw, quic},
		{"tuic", "tuic", quicRaw, quic},
		{"socks", "socks", noRaw, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return socksClientPacketConn(t, inPort, user, target)
		}},
		{"vmess", "vmess", vmessFamilyRaw, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return vmessClientPacketConn(t, inPort, user, target, false)
		}},
		{"vmess-xudp", "vmess", vmessFamilyRaw, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return vmessClientPacketConn(t, inPort, user, target, true)
		}},
		{"trojan", "trojan", noRaw, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return trojanUDPClient(t, inPort, user, target)
		}},
		{"vless", "vless", func(*testing.T) map[string]any { return map[string]any{"network": "tcp"} }, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return vlessUDPClient(t, inPort, user, target)
		}},
		{"shadowsocks", "shadowsocks", func(*testing.T) map[string]any { return map[string]any{"method": "aes-128-gcm"} }, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return ssUDPClient(t, inPort, user)
		}},
		{"juicity", "juicity", juicityFamilyRaw, func(t *testing.T, _ string, inPort int, user core.User) udpClient {
			return juicityUDPClient(t, inPort, user, target)
		}},
	}
}

// quicClientPacketConn 用 sing-quic 的 hy2 或 TUIC 客户端连上本机入站，返回它的 UDP 包通道。
func quicClientPacketConn(t *testing.T, proto string, port int, user core.User) net.PacketConn {
	t.Helper()
	ctx := context.Background()
	server := M.ParseSocksaddrHostPort("127.0.0.1", uint16(port))
	dialer := outbound.NewDirect("client", outbound.StrategyPreferIPv4, nil)
	var client interface {
		ListenPacket(ctx context.Context) (net.PacketConn, error)
		CloseWithError(error) error
	}
	var err error
	if proto == "hysteria2" {
		client, err = hy2.NewClient(hy2.ClientOptions{Context: ctx, Dialer: dialer, ServerAddress: server, Password: user.UUID, TLSConfig: deviceWiringQUICClientTLS()})
	} else {
		id := gofrsuuid.Must(gofrsuuid.FromString(user.UUID))
		client, err = tuic.NewClient(tuic.ClientOptions{Context: ctx, Dialer: dialer, ServerAddress: server, TLSConfig: deviceWiringQUICClientTLS(), UUID: [16]byte(id), Password: user.UUID})
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.CloseWithError(nil) })
	pc, err := client.ListenPacket(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	return pc
}

func vmessFamilyRaw(*testing.T) map[string]any { return map[string]any{"security": "aes-128-gcm"} }

// socksClientPacketConn 用 sing 的 SOCKS5 客户端（用户名、口令都是 UUID）做 UDP ASSOCIATE，返回它的 UDP 通道。
func socksClientPacketConn(t *testing.T, port int, user core.User, dest M.Socksaddr) net.PacketConn {
	t.Helper()
	server := M.ParseSocksaddrHostPort("127.0.0.1", uint16(port))
	client := socks.NewClient(outbound.NewDirect("client", outbound.StrategyPreferIPv4, nil), server, socks.Version5, user.UUID, user.UUID)
	pc, err := client.ListenPacket(context.Background(), dest)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	return pc
}

// vmessClientPacketConn 用 sing-vmess 客户端建到 dest 的 UDP 会话；xudp 为真时走 XUDP（mux 的 UDP 子流）。
func vmessClientPacketConn(t *testing.T, port int, user core.User, dest M.Socksaddr, xudp bool) net.PacketConn {
	t.Helper()
	raw, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	client, err := vmessref.NewClient(user.UUID, "aes-128-gcm", 0)
	if err != nil {
		t.Fatal(err)
	}
	var pc net.PacketConn
	if xudp {
		pc, err = client.DialXUDPPacketConn(raw, dest)
	} else {
		pc, err = client.DialPacketConn(raw, dest)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	return pc
}

func noRaw(*testing.T) map[string]any { return map[string]any{} }

func juicityFamilyRaw(t *testing.T) map[string]any {
	certPath, keyPath := testXHTTPServerCertFiles(t)
	return map[string]any{"cert_path": certPath, "key_path": keyPath, "network": "udp"}
}

// udpClient 是用例里客户端那一端：经代理发一包、收一包。net.PacketConn 直接满足；流式封装的协议（Trojan、VLESS、
// Juicity）由 streamUDPClient 包一层，目标在建会话时已定，WriteTo 的地址不用。
type udpClient interface {
	WriteTo(p []byte, addr net.Addr) (int, error)
	ReadFrom(p []byte) (int, net.Addr, error)
	SetReadDeadline(t time.Time) error
}

type streamUDPClient struct {
	deadline func(time.Time) error
	send     func([]byte) error
	recv     func() ([]byte, error)
}

func (c streamUDPClient) WriteTo(p []byte, _ net.Addr) (int, error) { return len(p), c.send(p) }
func (c streamUDPClient) SetReadDeadline(t time.Time) error         { return c.deadline(t) }
func (c streamUDPClient) ReadFrom(p []byte) (int, net.Addr, error) {
	b, err := c.recv()
	return copy(p, b), nil, err
}

func dialFamilyTCP(t *testing.T, port int) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// trojanUDPClient 建一个发往 dest（域名）的 Trojan UDP 会话。
func trojanUDPClient(t *testing.T, port int, user core.User, dest M.Socksaddr) udpClient {
	t.Helper()
	conn := dialFamilyTCP(t, port)
	target := vlessDestination{Domain: dest.Fqdn, Host: dest.Fqdn, Port: dest.Port}
	address, err := marshalTrojanAddress(target)
	if err != nil {
		t.Fatal(err)
	}
	header := append([]byte(trojanPasswordProof(user.UUID)+"\r\n"), trojanCommandUDP)
	header = append(append(header, address...), '\r', '\n')
	if _, err := conn.Write(header); err != nil {
		t.Fatal(err)
	}
	scratch := make([]byte, trojanUDPMaxPacket)
	return streamUDPClient{
		deadline: conn.SetReadDeadline,
		send:     func(p []byte) error { return writeTrojanUDPPacket(conn, target, p) },
		recv: func() ([]byte, error) {
			_, payload, err := readTrojanUDPPacket(conn, scratch)
			return payload, err
		},
	}
}

// vlessUDPClient 建一个发往 dest（域名）的 VLESS UDP 会话；回包前先收 2 字节的响应头。
func vlessUDPClient(t *testing.T, port int, user core.User, dest M.Socksaddr) udpClient {
	t.Helper()
	conn := dialFamilyTCP(t, port)
	id := uuid.MustParse(user.UUID)
	header := append([]byte{vlessVersion}, id[:]...)
	header = append(header, 0, vlessUDP, byte(dest.Port>>8), byte(dest.Port), 2, byte(len(dest.Fqdn)))
	header = append(header, dest.Fqdn...)
	if _, err := conn.Write(header); err != nil {
		t.Fatal(err)
	}
	gotResponse := false
	return streamUDPClient{
		deadline: conn.SetReadDeadline,
		send:     func(p []byte) error { return writeVLESSUDPPacket(conn, p) },
		recv: func() ([]byte, error) {
			if !gotResponse {
				var response [2]byte
				if _, err := io.ReadFull(conn, response[:]); err != nil {
					return nil, err
				}
				gotResponse = true
			}
			return readVLESSUDPPacket(conn)
		},
	}
}

// ssUDPClient 建一个经典 SS（aes-128-gcm）的 UDP 客户端；每个包自带目标地址。
func ssUDPClient(t *testing.T, port int, user core.User) udpClient {
	t.Helper()
	raw, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	method, err := SS.CreateMethod(context.Background(), "aes-128-gcm", SS.MethodOptions{Password: user.UUID})
	if err != nil {
		t.Fatal(err)
	}
	return method.DialPacketConn(raw)
}

// juicityUDPClient 连上 Juicity 入站、认证后开一条发往 dest（域名）的 UDP 流。
func juicityUDPClient(t *testing.T, port int, user core.User, dest M.Socksaddr) udpClient {
	t.Helper()
	client := dialJuicityClient(t, port, user.UUID)
	stream, err := client.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	target := juicityAddress{Host: dest.Fqdn, Port: dest.Port}
	if _, err := stream.Write(append([]byte{juicityNetworkUDP}, marshalJuicityAddress(target)...)); err != nil {
		t.Fatal(err)
	}
	return streamUDPClient{
		deadline: stream.SetReadDeadline,
		send: func(p []byte) error {
			_, err := stream.Write(marshalJuicityPacket(target, p))
			return err
		},
		recv: func() ([]byte, error) {
			_, payload, err := readJuicityPacket(stream)
			return payload, err
		},
	}
}

// SOCKS5 的 UDP 先分流、再解析：拦截规则按域名命中的包不去查 DNS。假 DNS 服务器接管进程默认解析器
// （net.DefaultResolver：系统解析器、net.ResolveUDPAddr 都经它），记下被问到的名字。同一个关联先发一包给被拦的
// 域名，再发一包给回显（IP 目标、直连）：上行逐包顺序处理，回显到了，前一包就已经处理完。改前（先解析再分流）
// 被拦的域名照样被问一次。
func TestSOCKSUDPBlockedDomainNotResolved(t *testing.T) {
	const blocked = "blocked-by-rule.test"
	queries := fakeDNSQueries(t)
	echo := startUDPWiringEcho(t)
	user := core.User{ID: 7312, UUID: "socks-udp-blocked-domain"}
	routing := &core.Routing{Routes: []core.Route{{Matcher: map[string]any{"domain": blocked}, OutboundTag: BlockTag}}}
	_, inPort, _ := startLifecycleCore(t, lifecycleProto{name: "socks", raw: map[string]any{}, routing: routing}, []core.User{user})
	pc := socksClientPacketConn(t, inPort, user, M.Socksaddr{Fqdn: blocked, Port: 9})
	if _, err := pc.WriteTo([]byte("x"), M.Socksaddr{Fqdn: blocked, Port: 9}); err != nil {
		t.Fatal(err)
	}
	if err := deviceWiringUDPEcho(pc, echo.addr(), echo.nextPayload()); err != nil {
		t.Fatalf("回显没回来：%v", err)
	}
	for _, name := range queries() {
		if strings.HasPrefix(name, blocked) {
			t.Fatalf("被拦的域名去查了 DNS：%v", queries())
		}
	}
	// 对照：假 DNS 确实接住了默认解析器，上面的「没问到」不是因为没接上。
	_, _ = net.DefaultResolver.LookupNetIP(context.Background(), "ip", "probe.test")
	if !slices.ContainsFunc(queries(), func(n string) bool { return strings.HasPrefix(n, "probe.test") }) {
		t.Fatalf("假 DNS 没接住默认解析器：%v", queries())
	}
}

// fakeDNSQueries 起一个假 DNS 服务器并把 net.DefaultResolver 指过去（测试结束还原），一律回 NXDOMAIN；
// 返回到目前为止被问到的名字。只改 DefaultResolver 的字段：系统解析器缓存的是同一个指针。
func fakeDNSQueries(t *testing.T) func() []string {
	t.Helper()
	srv, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var names []string
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := srv.ReadFrom(buf)
			if err != nil {
				return
			}
			name, end := dnsQuestionName(buf[:n])
			if end < 0 {
				continue
			}
			mu.Lock()
			names = append(names, name)
			mu.Unlock()
			resp := slices.Clone(buf[:end])
			resp[2], resp[3] = 0x81, 0x83 // 应答、递归可用、NXDOMAIN
			clear(resp[6:12])             // 没有回答、授权、附加记录（问题里的 EDNS 不带回）
			_, _ = srv.WriteTo(resp, from)
		}
	}()
	r := net.DefaultResolver
	preferGo, dial := r.PreferGo, r.Dial
	r.PreferGo = true
	r.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "udp4", srv.LocalAddr().String())
	}
	t.Cleanup(func() {
		r.PreferGo, r.Dial = preferGo, dial
		_ = srv.Close()
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(names)
	}
}

// dnsQuestionName 取 DNS 查询里第一个问题的名字，返回名字与问题段（含类型、类）结束的位置；格式不对返回 -1。
func dnsQuestionName(b []byte) (string, int) {
	var labels []string
	off := 12
	for off < len(b) {
		l := int(b[off])
		off++
		if l == 0 {
			if off+4 > len(b) {
				return "", -1
			}
			return strings.Join(labels, "."), off + 4
		}
		if l > 63 || off+l > len(b) {
			return "", -1
		}
		labels = append(labels, string(b[off:off+l]))
		off += l
	}
	return "", -1
}
