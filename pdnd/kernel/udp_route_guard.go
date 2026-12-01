package kernel

// UDP 会话的路由在建会话时按首包目标选定；之后发往别的目标的包要按该目标再查一次路由，
// 出站 tag 与会话的上游不一致（含 block）就丢包，不改会话的上游（SS 的 UDP 与 hy2 / TUIC 共用）。

import (
	"context"
	"net"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
)

// udpRouteSelector 是能报出 route.Meta 会走哪个出站的数据面（NativeCore 的 routedDataPlane 与测试替身实现它）；
// 路由还没就绪时 ok 为 false。routed 是分流为域名目标做过的解析（没解析为 nil），发包时带上它，直连只发往分流
// 判过的地址（outbound.Routed）。ctx 管按需解析等多久，传会话的 ctx。
type udpRouteSelector interface {
	SelectRoute(ctx context.Context, meta route.Meta) (tag string, routed *outbound.Routed, ok bool)
}

// selectUDPRoute 报告 meta 会走哪个出站 tag；数据面不支持查询（或路由还没就绪）时 ok 为 false。
func selectUDPRoute(ctx context.Context, plane DataPlane, meta route.Meta) (tag string, routed *outbound.Routed, ok bool) {
	if p, isSelector := plane.(udpRouteSelector); isSelector {
		return p.SelectRoute(ctx, meta)
	}
	return "", nil, false
}

// udpRouteGuard 是 hy2 / TUIC 一个 UDP 会话的逐包路由复查（对应上游 GHSA-vgrc-hq28-p3xp：只按首包
// 查路由时，首包放行之后发往被 block 目标的包会跟着首包的上游出去）。只在上行 goroutine 里用，不加锁。
// last 缓存最近一个通过检查的目标与它分流时的解析，同一目标连续发包只比较一次、不查路由，发包一直用那次的解析。
type udpRouteGuard struct {
	ctx        context.Context // 会话的 ctx：复查时的按需解析随会话结束
	plane      DataPlane
	meta       route.Meta // 会话的来源、用户、协议；复查时只换目标字段
	tag        string
	ok         bool
	last       M.Socksaddr
	lastRouted *outbound.Routed
	// sniff 非 nil 时会话的上游是按需嗅探的包装（sniff_packet.go）：会话实际走的出站要等嗅探定下来、
	// 按嗅探补全后的 meta 才知道，可能与按首包 meta 查出的 tag 不同。定下来之后换成实际的 tag、清掉 sniff。
	sniff *sniffPacketConn
}

// newUDPRouteGuard 在建上游之前按首包的 meta 查出会话的出站 tag；first 是首包目标，不再复查。建上游时把
// firstRouted 放进 ctx（ListenUDP 再分流一次时用同一份解析，判出同一个出站）。
func newUDPRouteGuard(ctx context.Context, plane DataPlane, meta route.Meta, first M.Socksaddr) *udpRouteGuard {
	tag, routed, ok := selectUDPRoute(ctx, plane, meta)
	return &udpRouteGuard{ctx: ctx, plane: plane, meta: meta, tag: tag, ok: ok, last: first, lastRouted: routed}
}

// firstRouted 是首包目标分流时的解析（没解析为 nil）。
func (g *udpRouteGuard) firstRouted() *outbound.Routed { return g.lastRouted }

// allows 报告发往 destination 的包能否走会话的上游，并交回发包要用的分流解析（没解析为 nil）。nil 守卫与查不了
// 路由的数据面放行（与 SS 一致）。
func (g *udpRouteGuard) allows(destination M.Socksaddr) (*outbound.Routed, bool) {
	if g == nil || !g.ok {
		return nil, true
	}
	if destination == g.last {
		return g.lastRouted, true
	}
	if g.sniff != nil {
		// 嗅探定下来之前不知道会话走哪个出站：发往别的目标的包先丢（UDP 允许丢包）。不能按首包 meta 的 tag 放：
		// 「quic → direct、其余 udp → block」时首包嗅出 quic 走 direct，按未嗅探的 tag（block）放行发往别处的包，
		// 等于让被拦的流量跟着 QUIC 会话出去。
		meta, settled := g.sniff.routedMeta()
		if !settled {
			return nil, false
		}
		if g.tag, _, g.ok = selectUDPRoute(g.ctx, g.plane, meta); !g.ok {
			return nil, false
		}
		g.sniff = nil
	}
	meta := g.meta
	meta.Domain, meta.IP, meta.Port = destination.Fqdn, destination.Addr, destination.Port
	tag, routed, ok := selectUDPRoute(g.ctx, g.plane, meta)
	if !ok || tag != g.tag {
		return nil, false
	}
	g.last, g.lastRouted = destination, routed
	return routed, true
}

// follow 让守卫按会话上游实际走的出站复查（见 sniff 字段）；上游不是嗅探包装时什么都不做。
func (g *udpRouteGuard) follow(upstream net.PacketConn) {
	if g != nil {
		g.sniff, _ = upstream.(*sniffPacketConn)
	}
}
