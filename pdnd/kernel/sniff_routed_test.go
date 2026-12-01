package kernel

// 按需嗅探与分流的按需解析（#126）合在一起时的口径：嗅探前判 block 要带解析；嗅探后按那次分流的解析发包。

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
)

// 域名目标，「app_protocol tls → 直连」排在「IP 段 → 拦截」前面：解析到段内的，嗅出 tls 也照拦（嗅探前的 meta 已判成
// block，只能多拦），改前嗅探前那次不带解析、比不上 IP 段，嗅出 tls 就拨通了。解析到段外的照常拨通。两格都只问一次
// DNS：按嗅探后的 meta 再分流复用嗅探前那次的结果，直连也不另查（site.test 系统解析答不出）。
func TestSniffedDomainTargetHonorsResolvedIPBlock(t *testing.T) {
	allowLoopbackTargets(t)
	withSniffTimeout(t, 5*time.Second)
	for _, c := range []struct {
		name, block string
		dialed      bool
	}{
		{"解析到拦截段内：照拦", "127.0.0.0/8", false},
		{"对照：解析到段外，照常拨通", "192.0.2.0/24", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := newSniffUpstreamServer(t)
			port := uint16(srv.ln.Addr().(*net.TCPAddr).Port)
			rl := useRuleResolver(t, &countingUpstream{table: map[string][]netip.Addr{"site.test": {netip.MustParseAddr("127.0.0.1")}}})
			plane := sniffTestPlane(t,
				core.Route{Matcher: map[string]any{"app_protocol": "tls"}, OutboundTag: DirectTag},
				core.Route{Matcher: map[string]any{"ip_cidr": c.block}, OutboundTag: BlockTag})
			dest := M.Socksaddr{Fqdn: "site.test", Port: port}
			conn, err := plane.DialTCP(context.Background(), route.Meta{Domain: dest.Fqdn, Port: port, Network: "tcp", Protocol: "vless"}, dest)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_, werr := conn.Write(sniffClientHello(t, "www.example.com"))
			if c.dialed {
				if werr != nil {
					t.Fatalf("段外的目标应拨通：%v", werr)
				}
				srv.accept(t)
			} else {
				if werr == nil {
					t.Fatal("解析到拦截段内，嗅出 tls 也不该放行")
				}
				expectNoAccept(t, srv, 200*time.Millisecond)
			}
			if n := rl.asked("site.test"); n != 1 {
				t.Fatalf("分流解析了 site.test %d 次，期望 1 次", n)
			}
		})
	}
}

// 会话首包发往域名，「quic + 127.0.0.2/32 → 直连」「quic → 拦截」、兜底直连：嗅探前按兜底判，能连解析出的全部
// （127.0.0.1、.2，prefer_ipv4 挑 .1）；嗅出 quic 后命中第一条，只能连 .2。包装发排队的包、定下来后再发往首包目标的包，
// 都要按嗅探后那次分流的解析发（回显带 "2"）。改前 hy2 / TUIC、SS 建上游时 ctx 里带着嗅探前那份，包装与会话之后的包
// 照它发往 .1，QUIC 发到了「quic → 拦截」管着的地址。其余协议建上游时 ctx 里不带，是对照。全程只问一次 DNS。
func TestSniffedUDPSendsToSniffedRouteAddrs(t *testing.T) {
	port := twoAddrEchoUDP(t)
	withSniffTimeout(t, 5*time.Second)
	target := M.Socksaddr{Fqdn: "two.test", Port: port}
	routing := routedRouting(outbound.StrategyPreferIPv4, "d",
		core.Route{Matcher: map[string]any{"app_protocol": "quic", "ip_cidr": "127.0.0.2/32"}, OutboundTag: "d"},
		core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag})
	pkts := sniffQUICInitials(t, "video.example.com")
	for _, proto := range udpFamilyProtos(target) {
		if proto.name == "vmess-xudp" {
			continue // VMess mux 的 UDP 每个包各建一次上游、只等 2 秒回包：跨包的 ClientHello 收不全，按没嗅探的 meta 发（见规则文件）
		}
		t.Run(proto.name, func(t *testing.T) {
			rl := useRuleResolver(t, &countingUpstream{table: map[string][]netip.Addr{
				"two.test": {netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("127.0.0.2")},
			}})
			user := core.User{ID: 7316, UUID: "6b1f6f2e-2a43-4c38-9f36-6f7f3c0a7416"}
			_, inPort, _ := startLifecycleCore(t, lifecycleProto{name: proto.inbound, raw: proto.raw(t), routing: routing}, []core.User{user})
			pc := proto.open(t, proto.inbound, inPort, user)
			// 首包建会话（SS、VMess XUDP 建好之前到的包丢掉），稍等再发其余的：丢了 Initial 嗅探收不全，就测不到嗅探后的分流
			for i, p := range pkts {
				_, _ = pc.WriteTo(p, target)
				if i == 0 {
					time.Sleep(300 * time.Millisecond)
				}
			}
			for i := range pkts {
				if got := readEchoTag(pc); got != "2" {
					t.Fatalf("第 %d 个 QUIC 包回显自 %q，期望 \"2\"（只发往嗅探后规则判过的 127.0.0.2）", i+1, got)
				}
			}
			// 定下来后再发两个：第一个复查时换掉会话记着的解析，第二个用换过的那份（SS 的 routedVia）
			for _, p := range []string{"y", "z"} {
				_, _ = pc.WriteTo([]byte(p), target)
				if got := readEchoTag(pc); got != "2" {
					t.Fatalf("定下来后发往首包目标的包 %q 回显自 %q，期望 \"2\"", p, got)
				}
			}
			if n := rl.asked("two.test"); n != 1 {
				t.Fatalf("分流解析了 two.test %d 次，期望 1 次", n)
			}
		})
	}
}

// readEchoTag 读一个 twoAddrEchoUDP 的回显，返回它补在末尾的标记（"1" / "2"）；2 秒内没收到返回空。
func readEchoTag(pc udpClient) string {
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 4096)
	n, _, err := pc.ReadFrom(buf)
	if err != nil || n == 0 {
		return ""
	}
	return strings.TrimSpace(string(buf[n-1 : n]))
}
