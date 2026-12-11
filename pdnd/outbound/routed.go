package outbound

import (
	"context"
	"net/netip"
	"strings"
)

// Routed 是分流为一个域名目标做过的解析（kernel 比 IP 类规则时按需解析，route.Resolution）。经 ctx 交给直连出站：
// 路由按哪些地址判的，直连就只连这些，不再查第二次 DNS。第二次可能答出别的地址（TTL 到期换地址、DNS 重绑定、
// ipv4_only 等策略查的是另一条缓存），连上的地址就绕过了刚比过的 IP 类规则。
type Routed struct {
	host string // 规范化的域名（小写、去结尾点），只对同一个名字生效
	// Use 是直连能连的地址（route.Resolution.Use）：命中的是 IP 类规则时只有满足它的那部分，否则是解析出的全部；
	// 为空表示路由时解析失败或没有满足的地址，直连失败、不再另查。
	Use []netip.Addr
	// All 是路由时解析出的全部地址：同一个名字再分流一次（UDP 会话建上游时）时当解析结果用，判出同一个出站。
	All []netip.Addr
}

// Unrestricted 返回同一份解析、但不再限定能连的地址（Use 换成全部地址）；r 为 nil 时返回 nil。
// 嗅探后再分流时用：嗅探前那次按 IP 类规则收窄的 Use 只对那条规则成立，再分流命中别的规则（不看 IP 的）时不该沿用。
func (r *Routed) Unrestricted() *Routed {
	if r == nil {
		return nil
	}
	return &Routed{host: r.host, All: r.All, Use: r.All}
}

// NewRouted 记下 host 在分流时解析出的地址。
func NewRouted(host string, all, use []netip.Addr) *Routed {
	return &Routed{host: routedHost(host), All: all, Use: use}
}

type routedKey struct{}

// WithRouted 把 r 放进 ctx；r 为 nil 时原样返回。
func WithRouted(ctx context.Context, r *Routed) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, routedKey{}, r)
}

// WithoutRouted 遮住 ctx 里的分流解析：之后 RoutedFrom 一律返回 nil，UDP 租约按自己建上游时记下的那份解析。
// 嗅探包装（kernel 的 sniffPacketConn）用它：调用方 ctx 里那份是按嗅探前的 meta 判的，包装的上游是按嗅探后的 meta
// 分流建的，两次命中的规则可能不同，能连的地址（Use）也不同。
func WithoutRouted(ctx context.Context) context.Context {
	if ctx.Value(routedKey{}) == nil {
		return ctx
	}
	return context.WithValue(ctx, routedKey{}, (*Routed)(nil))
}

// RoutedFrom 取 ctx 里为 host 做过的解析；没有、或是别的名字的，返回 nil。
func RoutedFrom(ctx context.Context, host string) *Routed {
	r, _ := ctx.Value(routedKey{}).(*Routed)
	if r == nil || r.host != routedHost(host) {
		return nil
	}
	return r
}

// routedHost 与 route.Engine 比域名时同一个规范化。
func routedHost(host string) string {
	return strings.ToLower(strings.TrimRight(host, "."))
}

// routedResolver 是建上游时带着分流解析结果的 UDP 租约交出的解析：这条会话之后发往同一个名字的包，一直用分流时
// 的地址（会话的出站就是按它们选的）。调用方的 ctx 里已经有这个名字的结果（hy2 / TUIC、SS 按目标复查时放的）就用那份。
type routedResolver struct {
	DomainResolver
	routed *Routed
}

func (r routedResolver) ResolveDomain(ctx context.Context, host string) ([]netip.Addr, error) {
	if r.routed.host == routedHost(host) && RoutedFrom(ctx, host) == nil {
		ctx = WithRouted(ctx, r.routed)
	}
	return r.DomainResolver.ResolveDomain(ctx, host)
}
