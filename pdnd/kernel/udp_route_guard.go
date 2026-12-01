package kernel

// UDP 会话的路由在建会话时按首包目标选定；之后发往别的目标的包要按该目标再查一次路由，
// 出站 tag 与会话的上游不一致（含 block）就丢包，不改会话的上游（SS 的 UDP 与 hy2 / TUIC 共用）。

import (
	"context"
	"net"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	"github.com/aegispanel/nodeagent/sniff"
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

// allows 报告发往 destination 的包 payload 能否走会话的上游，并交回发包要用的分流解析（没解析为 nil）。nil 守卫与查不了
// 路由的数据面放行（与 SS 一致）。
func (g *udpRouteGuard) allows(destination M.Socksaddr, payload []byte) (*outbound.Routed, bool) {
	if g == nil || !g.ok {
		return nil, true
	}
	if g.sniff != nil {
		// 嗅探定下来之前不知道会话走哪个出站：发往别的目标的包先丢（UDP 允许丢包）。不能按首包 meta 的 tag 放：
		// 「quic → direct、其余 udp → block」时首包嗅出 quic 走 direct，按未嗅探的 tag（block）放行发往别处的包，
		// 等于让被拦的流量跟着 QUIC 会话出去。首包目标照常交给包装，不带解析：包装按租约记下的、嗅探后那次分流的
		// 解析发；首包分流时那份（lastRouted）是按嗅探前的 meta 判的，定下来后换成包装交回的那份（同 nativecore 的
		// ListenUDP）。复算会话的出站也带着它，不再问一次 DNS。
		meta, via, settled := g.sniff.routedMeta()
		if !settled {
			return nil, destination == g.last
		}
		if g.tag, _, g.ok = selectUDPRoute(outbound.WithRouted(g.ctx, via), g.plane, meta); !g.ok {
			return nil, false
		}
		g.sniff, g.lastRouted = nil, via
	}
	if destination == g.last {
		return g.lastRouted, true
	}
	meta := g.meta
	meta.Domain, meta.IP, meta.Port = destination.Fqdn, destination.Addr, destination.Port
	routed, ok := udpRouteMatches(g.ctx, g.plane, meta, payload, g.tag)
	if !ok {
		return nil, false
	}
	g.last, g.lastRouted = destination, routed
	return routed, true
}

// udpSniffSelector 是能报告「发往 meta 的包值不值得嗅探」的数据面（routedDataPlane）。
type udpSniffSelector interface {
	NeedsSniff(route.Meta) bool
}

// udpRouteMatches 报告会话换到新目标 meta 时，这个目标的第一个包 payload 能否走出站 tag 的会话上游。
// 先按目标本身查；规则用得上嗅探时，这个包再单独过一次 QUIC 嗅探（认得出协议，ClientHello 在这一包里收全时也补域名），
// 按补全后的 meta 再查一次，两次都要是 tag：不然「quic → block」能靠先发一个别的包把会话定成直连、再往别处发 QUIC 绕过
// （#117 审查 Y3）。嗅探结果只能多拦、不能少拦：按目标本身已经不放的，嗅出什么都不放。
// 只看每个新目标的第一个包，是尽力而为：发往同一目标的后续包不再嗅探（先往这个目标发一个别的包、再发 QUIC 仍然过得去），
// ClientHello 跨包时域名类条件拿不到嗅出的域名。逐包嗅探要在全入站共用的读循环里给每个 Initial 解一次密，代价不划算。
//
// routed 是按目标本身分流时的解析（发包用它，嗅出的域名只用来比规则，不改发往哪里）。两次查询用同一个 meta.ResolveIP：
// SS 的读循环装的只查缓存的那个，第二次没命中照样记成 pending（见 ssUDPSession.routeAllows）。
func udpRouteMatches(ctx context.Context, plane DataPlane, meta route.Meta, payload []byte, tag string) (*outbound.Routed, bool) {
	got, routed, ok := selectUDPRoute(ctx, plane, meta)
	if !ok || got != tag {
		return nil, false
	}
	s, ok := plane.(udpSniffSelector)
	if !ok || len(payload) == 0 || !s.NeedsSniff(meta) {
		return routed, true
	}
	var q sniff.QUICSniffer
	r, _ := q.Add(payload)
	if r.Protocol == "" {
		return routed, true
	}
	got, _, ok = selectUDPRoute(ctx, plane, sniffedMeta(meta, r))
	if !ok || got != tag {
		return nil, false
	}
	return routed, true
}

// follow 让守卫按会话上游实际走的出站复查（见 sniff 字段）；上游不是嗅探包装时什么都不做。
func (g *udpRouteGuard) follow(upstream net.PacketConn) {
	if g != nil {
		g.sniff, _ = upstream.(*sniffPacketConn)
	}
}
