package kernel

// UDP 会话的路由在建会话时按首包目标选定；之后发往别的目标的包要按该目标再查一次路由，
// 出站 tag 与会话的上游不一致（含 block）就丢包，不改会话的上游（SS 的 UDP 与 hy2 / TUIC 共用）。

import (
	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/route"
)

// udpRouteSelector 是能报出 route.Meta 会走哪个出站的数据面（NativeCore 的 routedDataPlane 与测试替身实现它）；
// 路由还没就绪时 ok 为 false。
type udpRouteSelector interface {
	SelectRoute(route.Meta) (tag string, ok bool)
}

// selectUDPRoute 报告 meta 会走哪个出站 tag；数据面不支持查询（或路由还没就绪）时 ok 为 false。
func selectUDPRoute(plane DataPlane, meta route.Meta) (tag string, ok bool) {
	if p, isSelector := plane.(udpRouteSelector); isSelector {
		return p.SelectRoute(meta)
	}
	return "", false
}

// udpRouteGuard 是 hy2 / TUIC 一个 UDP 会话的逐包路由复查（对应上游 GHSA-vgrc-hq28-p3xp：只按首包
// 查路由时，首包放行之后发往被 block 目标的包会跟着首包的上游出去）。只在上行 goroutine 里用，不加锁。
// last 缓存最近一个通过检查的目标，同一目标连续发包只比较一次、不查路由。
type udpRouteGuard struct {
	plane DataPlane
	meta  route.Meta // 会话的来源、用户、协议；复查时只换目标字段
	tag   string
	ok    bool
	last  M.Socksaddr
}

// newUDPRouteGuard 在建上游之前按首包的 meta 查出会话的出站 tag；first 是首包目标，不再复查。
func newUDPRouteGuard(plane DataPlane, meta route.Meta, first M.Socksaddr) *udpRouteGuard {
	tag, ok := selectUDPRoute(plane, meta)
	return &udpRouteGuard{plane: plane, meta: meta, tag: tag, ok: ok, last: first}
}

// allows 报告发往 destination 的包能否走会话的上游。nil 守卫与查不了路由的数据面放行（与 SS 一致）。
func (g *udpRouteGuard) allows(destination M.Socksaddr) bool {
	if g == nil || !g.ok || destination == g.last {
		return true
	}
	meta := g.meta
	meta.Domain, meta.IP, meta.Port = destination.Fqdn, destination.Addr, destination.Port
	if tag, ok := selectUDPRoute(g.plane, meta); !ok || tag != g.tag {
		return false
	}
	g.last = destination
	return true
}
