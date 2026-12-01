package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"testing"
	"time"

	gofrsuuid "github.com/gofrs/uuid/v5"
	hy2 "github.com/sagernet/sing-quic/hysteria2"
	tuic "github.com/sagernet/sing-quic/tuic"
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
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
				if got := addr.AddrPort().Addr().Unmap(); got != tc.want {
					t.Fatalf("挑了 %v，期望 %v", got, tc.want)
				}
				if _, err := upstream.WriteTo([]byte("x"), addr); err != nil {
					t.Fatalf("上游 %v 发不出去：%v", upstream.LocalAddr(), err)
				}
			})
		}
	}
}

// 经真实 NativeCore 与 hy2、TUIC 客户端：UDP 发往 localhost（/etc/hosts 里 127.0.0.1 与 ::1 都有），按直连出站的
// domain_strategy 从对应的族送到回显，回显报它看到的来源族。改前这两个协议解析时不看上游 socket 也不看策略，取
// 系统解析的第一个（常是 ::1）：prefer_ipv4、ipv4_only 下 udp4 socket 写不出去，包悄悄丢掉。
func TestQUICUDPDomainFollowsDomainStrategy(t *testing.T) {
	echo, err := net.ListenPacket("udp", ":0") // 双栈：同一个端口收两族
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = echo.Close() })
	if addrs, _ := net.DefaultResolver.LookupNetIP(context.Background(), "ip", "localhost"); len(addrs) < 2 {
		t.Skipf("localhost 只解析出 %v，需要 IPv4 与 IPv6 各一个", addrs)
	}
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
	port := uint16(echo.LocalAddr().(*net.UDPAddr).Port)
	strategies := map[string]string{
		outbound.StrategyPreferIPv4: "4", outbound.StrategyIPv4Only: "4",
		outbound.StrategyPreferIPv6: "6", outbound.StrategyIPv6Only: "6",
	}
	for _, proto := range []string{"hysteria2", "tuic"} {
		for strategy, want := range strategies {
			t.Run(proto+"/"+strategy, func(t *testing.T) {
				user := core.User{ID: 7311, UUID: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7411"}
				routing := &core.Routing{Final: "d", Outbounds: []core.Outbound{{Tag: "d", Type: "direct", Settings: map[string]any{"domain_strategy": strategy}}}}
				_, inPort, _ := startLifecycleCore(t, lifecycleProto{name: proto, raw: deviceWiringTLSRaw(map[string]any{"network": "udp"})(t), routing: routing}, []core.User{user})
				pc := quicClientPacketConn(t, proto, inPort, user)
				var got string
				for range 3 { // UDP：丢一个包重发
					_, _ = pc.WriteTo([]byte("x"), M.Socksaddr{Fqdn: "localhost", Port: port})
					_ = pc.SetReadDeadline(time.Now().Add(time.Second))
					buf := make([]byte, 16)
					if n, _, err := pc.ReadFrom(buf); err == nil {
						got = string(buf[:n])
						break
					}
				}
				if got != "x"+want {
					t.Fatalf("回显 %q，期望 %q（从 IPv%s 送到）", got, "x"+want, want)
				}
			})
		}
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
