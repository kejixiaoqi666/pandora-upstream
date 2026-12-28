package kernel

// UDP 发往域名时按直连出站的 domain_strategy 选地址族，经真入站、真 NativeCore。
// 每种协议一个内核、一个入站，各格之间用 SetRouting 热换出站策略与分流，每格新开一个客户端会话，不再每格起一个内核。

import (
	"fmt"
	"testing"
	"time"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/outbound"
)

// udStartCore 同 startLifecycleCore，另在收尾时先删掉入站：Close 会等在途会话自然结束（SS 的 UDP 会话空闲 5 分钟
// 才收），最多等满 shutdown drain 的 5 秒；DelInbound 直接关，不等。
func udStartCore(t *testing.T, p lifecycleProto, users []core.User) (*NativeCore, int, string) {
	t.Helper()
	c, port, tag := startLifecycleCore(t, p, users)
	t.Cleanup(func() { _ = c.DelInbound(tag) })
	return c, port, tag
}

// udFamilyStrategies 是四种 domain_strategy 与它应当送达的地址族（回显补上的 "4" / "6"）。
var udFamilyStrategies = []struct{ strategy, family string }{
	{outbound.StrategyPreferIPv4, "4"},
	{outbound.StrategyIPv4Only, "4"},
	{outbound.StrategyPreferIPv6, "6"},
	{outbound.StrategyIPv6Only, "6"},
}

// udFamilyRouting：直连 d 按 strategy 解析、兜底走 d；sniff 为真时另加一条「quic → 拦截」，数据面因此先嗅探，
// 上游是嗅探包装（客户端发的不是 QUIC，最后仍走 d）。
func udFamilyRouting(strategy string, sniff bool) *core.Routing {
	var routes []core.Route
	if sniff {
		routes = append(routes, core.Route{Matcher: map[string]any{"app_protocol": "quic"}, OutboundTag: BlockTag})
	}
	return routedRouting(strategy, "d", routes...)
}

// udEchoOnce 发一包 payload 到 target，只发一次，等回显；返回回显内容（超时为空）。
func udEchoOnce(pc udpClient, target M.Socksaddr, payload string, wait time.Duration) string {
	if _, err := pc.WriteTo([]byte(payload), target); err != nil {
		return ""
	}
	_ = pc.SetReadDeadline(time.Now().Add(wait))
	buf := make([]byte, 2048)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		return ""
	}
	return string(buf[:n])
}

// 九种 UDP 路径各守一格：hy2、TUIC 的解析要看上游 socket 与策略，SOCKS5、VMess 不能用 net.ResolveUDPAddr，
// Trojan、VLESS、SS、Juicity 要把上游传给解析。每种协议四种策略 × 是否嗅探，第一包（会话刚建、嗅探包装还没定）
// 与第二包（上游已定、走调用方缓存的目标）都要从策略那一族送到。
func TestUDPDomainFollowsDomainStrategy(t *testing.T) {
	port := familyEchoUDP(t)
	target := M.Socksaddr{Fqdn: "localhost", Port: port}
	for i, proto := range udpFamilyProtos(target) {
		t.Run(proto.name, func(t *testing.T) {
			t.Parallel()
			user := core.User{ID: int64(7600 + i), UUID: fmt.Sprintf("6b1f6f2e-2a43-4c38-9f36-6f7f3c0a76%02d", i)}
			c, inPort, tag := udStartCore(t, lifecycleProto{name: proto.inbound, raw: proto.raw(t), routing: udFamilyRouting(outbound.StrategyPreferIPv4, false)}, []core.User{user})
			for _, sniff := range []bool{false, true} {
				for _, st := range udFamilyStrategies {
					t.Run(fmt.Sprintf("%s/嗅探=%v", st.strategy, sniff), func(t *testing.T) {
						if err := c.SetRouting(tag, udFamilyRouting(st.strategy, sniff)); err != nil {
							t.Fatal(err)
						}
						pc := proto.open(t, proto.inbound, inPort, user)
						want := "x" + st.family
						if got := familyEcho(pc, target, 3); got != want {
							t.Fatalf("第一包回显 %q，期望 %q", got, want)
						}
						// 第二包只发一次：上游已定，丢了或发错族都算错。
						if got := udEchoOnce(pc, target, "y", 2*time.Second); got != "y"+st.family {
							t.Fatalf("第二包回显 %q，期望 %q", got, "y"+st.family)
						}
					})
				}
			}
		})
	}
}
