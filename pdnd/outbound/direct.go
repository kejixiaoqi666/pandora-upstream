package outbound

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/udpbatch"

	M "github.com/sagernet/sing/common/metadata"
)

func init() {
	Register("direct", newDirect)
	Register("block", newBlock)
}

// 域名解析策略。
//
// 默认 prefer_ipv4：多数 VPS 在有 v6 的机器上会优先走 v6，结果是节点入口
// 是 v4、出口却是 v6。有些站点对 v6 段的判定和 v4 不同（风控、地区、
// 直接拒绝），用户遇到「这个节点某些网站打不开」而我们这边看不出异常。
//
// prefer 系是「先试一族，不通再试另一族」；only 系是硬性限定，
// 纯 v6 站点在 ipv4_only 下会变成打不开——这是明确的取舍，不是默认。
const (
	StrategyPreferIPv4 = "prefer_ipv4"
	StrategyPreferIPv6 = "prefer_ipv6"
	StrategyIPv4Only   = "ipv4_only"
	StrategyIPv6Only   = "ipv6_only"
)

// Direct 直连出站，同时也是其它出站连接上游时用的拨号器。
type Direct struct {
	instanceIdentity
	tag      string
	strategy string
	dialer   net.Dialer
	resolver Resolver
	// source 是绑定的源 IP（settings.send_through）；零值由系统选。绑了以后只按它的地址族拨：
	// 域名只解析这一族，IP 目标族不同直接报错（errSourceFamily）。
	source netip.Addr
}

// Resolver 解析域名。缺省是 SystemResolver（resolver.go：缓存、合并、超时、过期沿用）；
// 抽成接口是为了测试能换成假的。
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// NewDirect 供内部直接构造（其它出站需要一个拨号器时用）。r 为 nil 时用全进程共用的
// 带缓存系统解析器（SystemResolver）。
func NewDirect(tag, strategy string, r Resolver) *Direct {
	if strategy == "" {
		strategy = StrategyPreferIPv4
	}
	if r == nil {
		r = systemResolver
	}
	return &Direct{
		tag:      tag,
		strategy: strategy,
		dialer:   net.Dialer{Timeout: 10 * time.Second},
		resolver: r,
	}
}

func newDirect(o Options) (Outbound, error) {
	s := strings.ToLower(Str(o.Settings, "domain_strategy"))
	switch s {
	case "", StrategyPreferIPv4, StrategyPreferIPv6, StrategyIPv4Only, StrategyIPv6Only:
	default:
		return nil, fmt.Errorf("不认识的 domain_strategy %q", s)
	}
	source, err := SendThrough(o.Settings)
	if err != nil {
		return nil, err
	}
	d := NewDirect(o.Tag, s, nil)
	d.source = source
	return d, nil
}

// SendThroughKey 是出站 settings 里绑定源 IP 的键。direct 绑自己的 socket；代理类出站由 kernel.Build
// 另建一个带这个键的 direct 当连上游的拨号器（键在交给代理出站之前去掉）。
const SendThroughKey = "send_through"

// SendThrough 读 settings 的 send_through：IP 字面量（IPv4 映射地址按 IPv4），不收通配、组播、带 zone；
// 没给、null 或空串返回零值（不绑）。口径与面板 normalizeSendThrough 一致。
func SendThrough(settings map[string]any) (netip.Addr, error) {
	raw, ok := settings[SendThroughKey]
	if !ok || raw == nil {
		return netip.Addr{}, nil
	}
	text, ok := raw.(string)
	if !ok {
		return netip.Addr{}, fmt.Errorf("send_through 必须是字符串")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return netip.Addr{}, nil
	}
	addr, err := netip.ParseAddr(text)
	if err != nil || addr.Zone() != "" {
		return netip.Addr{}, fmt.Errorf("send_through 不是 IP 地址: %q", text)
	}
	addr = addr.Unmap()
	if addr.IsUnspecified() || addr.IsMulticast() {
		return netip.Addr{}, fmt.Errorf("send_through 不能是通配或组播地址: %q", text)
	}
	return addr, nil
}

// errSourceFamily 是目标与绑定的源 IP 不是同一个地址族：这条连接从这个源 IP 拨不出去。
func (d *Direct) errSourceFamily(dest netip.Addr) error {
	return fmt.Errorf("源 IP %s 与目标 %s 的地址族不同", d.source, dest)
}

// sourceMismatch 报告目标与绑定的源 IP 地址族是否不同；没绑源 IP 恒为 false。
func (d *Direct) sourceMismatch(dest netip.Addr) bool {
	return d.source.IsValid() && d.source.Is4() != dest.Unmap().Is4()
}

// dialerFor 返回这次拨号用的拨号器：绑了源 IP 时按网络类型填 LocalAddr（TCP 与 UDP 的地址类型不同）。
func (d *Direct) dialerFor(network string) *net.Dialer {
	if !d.source.IsValid() {
		return &d.dialer
	}
	dialer := d.dialer
	if strings.HasPrefix(network, "udp") {
		dialer.LocalAddr = net.UDPAddrFromAddrPort(netip.AddrPortFrom(d.source, 0))
	} else {
		dialer.LocalAddr = net.TCPAddrFromAddrPort(netip.AddrPortFrom(d.source, 0))
	}
	return &dialer
}

func (d *Direct) Tag() string  { return d.tag }
func (d *Direct) Type() string { return "direct" }
func (d *Direct) Close() error { return nil }

// DialTCP 是「用户给的目标」：默认拒绝私网目标（private_guard.go）。
func (d *Direct) DialTCP(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	return d.dial(ctx, "tcp", dest, true)
}

// ListenUDP 同上：默认逐包丢弃发往私网目标的包。
func (d *Direct) ListenUDP(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	if dest.IsIP() && destinationBlocked(dest.Addr) {
		return nil, ErrPrivateDestination
	}
	pc, err := d.ListenPacket(ctx, dest)
	if err != nil || !BlockPrivateDestinations() {
		return pc, err
	}
	return &guardedPacketConn{PacketConn: pc}, nil
}

// DialContext 实现 Dialer，供中转出站连接它们的上游（管理员配置，可以在内网，不把关）。
func (d *Direct) DialContext(ctx context.Context, network string, dest M.Socksaddr) (net.Conn, error) {
	return d.dial(ctx, network, dest, false)
}

// DialTCPPublic 是节点按面板配置自己发起的连接（出站组的检查）：口径同 core.DialPublic，解析出的每个 IP 预检只连公网、
// 不连本机（DNS 指向内网、本机网卡地址、本地路由都拦），连上后再核对没连回本机。不看 allow_private_destinations
// （那是给用户目标的开关）。源 IP 与地址族照旧。
func (d *Direct) DialTCPPublic(ctx context.Context, dest M.Socksaddr) (net.Conn, error) {
	return d.dialVia(ctx, "tcp", dest, false, func(ctx context.Context, dialer *net.Dialer, network, address string) (net.Conn, error) {
		return core.DialPublic(ctx, *dialer, network, address)
	})
}

func (d *Direct) dial(ctx context.Context, network string, dest M.Socksaddr, guard bool) (net.Conn, error) {
	return d.dialVia(ctx, network, dest, guard, func(ctx context.Context, dialer *net.Dialer, network, address string) (net.Conn, error) {
		return dialer.DialContext(ctx, network, address)
	})
}

// dialVia 解析并逐个地址拨号；connect 是对单个地址的拨号（普通拨号或 core.DialPublic）。
func (d *Direct) dialVia(ctx context.Context, network string, dest M.Socksaddr, guard bool,
	connect func(context.Context, *net.Dialer, string, string) (net.Conn, error)) (net.Conn, error) {
	if dest.IsIP() {
		if guard && destinationBlocked(dest.Addr) {
			return nil, ErrPrivateDestination
		}
		if d.sourceMismatch(dest.Addr) {
			return nil, d.errSourceFamily(dest.Addr)
		}
		return connect(ctx, d.dialerFor(network), network, dest.String())
	}
	// 用户目标（guard）按分流时的解析结果连（ctx 里的 Routed）；中转连自己的上游、出站组的检查是节点按配置
	// 发起的，与这条连接的分流无关，照常解析。
	var routed *Routed
	if guard {
		routed = RoutedFrom(ctx, dest.Fqdn)
	}
	addrs, err := d.resolveDomain(ctx, dest.Fqdn, routed)
	if err != nil {
		return nil, err
	}
	if guard {
		// 域名按解析出的实际 IP 判：只留公网地址，全是私网就拒绝（防 DNS 指向内网）。
		allowed := addrs[:0:0]
		for _, a := range addrs {
			if !destinationBlocked(a) {
				allowed = append(allowed, a)
			}
		}
		if len(allowed) == 0 {
			return nil, fmt.Errorf("连接 %s: %w", dest.Fqdn, ErrPrivateDestination)
		}
		addrs = allowed
	}
	// 逐个尝试。只试第一个的话，一个 IP 不通就整体失败，
	// 而多 A 记录站点里恰好有一个坏节点是常态。
	var lastErr error
	dialer := d.dialerFor(network)
	for _, a := range addrs {
		conn, err := connect(ctx, dialer, network, net.JoinHostPort(a.String(), fmt.Sprint(dest.Port)))
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用地址")
	}
	return nil, fmt.Errorf("连接 %s: %w", dest.Fqdn, lastErr)
}

func (d *Direct) ListenPacket(ctx context.Context, dest M.Socksaddr) (net.PacketConn, error) {
	if d.source.IsValid() {
		// 绑了源 IP：socket 绑在它上面，族跟着源 IP 走；IP 目标族不同直接报错
		if dest.IsIP() && d.sourceMismatch(dest.Addr) {
			return nil, d.errSourceFamily(dest.Addr)
		}
		network := "udp6"
		if d.source.Is4() {
			network = "udp4"
		}
		var lc net.ListenConfig
		pc, err := lc.ListenPacket(ctx, network, netip.AddrPortFrom(d.source, 0).String())
		if err != nil {
			return nil, err
		}
		udpbatch.EnlargeBuffers(pc)
		return pc, nil
	}
	// UDP 绑本地任意地址。目标是 v4 就绑 v4（hy2 的批量发只走 IPv4 socket），绑错族的话第一个包就会以
	// "address family mismatch" 失败。目标是 v6 字面量绑双栈 "udp"，不绑 "udp6"：udp6 会设 IPV6_V6ONLY，
	// 同一会话后面发往域名时按策略挑到的 IPv4 发不出去（network is unreachable），而内核挑族时把 [::] 当双栈
	// （kernel 的 pickUDPAddrFor）。
	network := "udp"
	if dest.IsIP() {
		if dest.Addr.Is4() || dest.Addr.Is4In6() {
			network = "udp4"
		}
	} else if d.strategy == StrategyIPv4Only {
		network = "udp4"
	} else if d.strategy == StrategyPreferIPv4 {
		// 有 IPv4 地址才绑 udp4（hy2 的批量发只走 IPv4 socket）；只有 IPv6 的域名绑双栈，与 TCP 一样回落到
		// IPv6，否则 udp4 socket 一个包也发不出去。解析走带缓存的解析器，内核随后按同一策略挑地址时命中缓存；
		// 解析失败照旧绑 udp4，由发包时的解析报错。
		if addrs, err := d.ResolveDomain(ctx, dest.Fqdn); err != nil || addrs[0].Unmap().Is4() {
			network = "udp4"
		}
	}
	var lc net.ListenConfig
	pc, err := lc.ListenPacket(ctx, network, ":0")
	if err != nil {
		return nil, err
	}
	udpbatch.EnlargeBuffers(pc) // 中继 socket 的默认缓冲约 200 KB，突发回程会被读协程的调度延迟顶满
	return pc, nil
}

// ResolveDomain 按 domain_strategy 解析（DomainResolver）：only 系只留那一族，prefer 系把那一族稳定地排在前面；
// 结果非空。TCP 拨号与内核给 UDP 域名目标挑地址都用它，都是用户目标：ctx 里有分流为这个名字做过的解析（Routed）
// 时不再查 DNS，从它的 Use 里按同样的策略取舍、排序，取舍后为空就报错。
func (d *Direct) ResolveDomain(ctx context.Context, host string) ([]netip.Addr, error) {
	return d.resolveDomain(ctx, host, RoutedFrom(ctx, host))
}

func (d *Direct) resolveDomain(ctx context.Context, host string, routed *Routed) ([]netip.Addr, error) {
	network := "ip"
	switch {
	case d.source.IsValid() && d.source.Is4():
		network = "ip4" // 绑了源 IP 只解析它那一族：另一族的地址从这个源 IP 拨不出去
	case d.source.IsValid():
		network = "ip6"
	case d.strategy == StrategyIPv4Only:
		network = "ip4"
	case d.strategy == StrategyIPv6Only:
		network = "ip6"
	}
	var addrs []netip.Addr
	if routed != nil {
		for _, a := range routed.Use {
			if network == "ip" || (network == "ip4") == (a.Is4() || a.Is4In6()) {
				addrs = append(addrs, a)
			}
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("连接 %s：分流按解析结果判定后没有本出站能连的地址", host)
		}
	} else {
		var err error
		if addrs, err = d.resolver.LookupNetIP(ctx, network, host); err != nil {
			return nil, err
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("解析 %s 得到空结果", host)
		}
	}

	if d.strategy == StrategyPreferIPv4 || d.strategy == StrategyPreferIPv6 {
		preferV4 := d.strategy == StrategyPreferIPv4
		var first, second []netip.Addr
		for _, a := range addrs {
			isV4 := a.Is4() || a.Is4In6()
			if isV4 == preferV4 {
				first = append(first, a)
			} else {
				second = append(second, a)
			}
		}
		// 稳定分组而不是排序：同一族内部保持解析返回的顺序，
		// 那个顺序通常已经被 DNS 服务器按就近做过安排。
		addrs = append(first, second...)
	}
	return addrs, nil
}

//------------------------------------------------------------------------------

// Block 拒绝出站。
//
// 返回错误而不是返回一个立刻 EOF 的连接：调用方需要能区分「连上了但对方
// 立即断开」和「被规则拒绝」，前者要重试，后者不该重试。
type Block struct {
	instanceIdentity
	tag string
}

func newBlock(o Options) (Outbound, error) { return &Block{tag: o.Tag}, nil }

func (b *Block) Tag() string  { return b.tag }
func (b *Block) Type() string { return "block" }
func (b *Block) Close() error { return nil }

// ErrBlocked 是被分流规则拒绝。
var ErrBlocked = fmt.Errorf("目标被规则拒绝")

func (b *Block) DialTCP(context.Context, M.Socksaddr) (net.Conn, error) {
	return nil, ErrBlocked
}
func (b *Block) ListenUDP(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, ErrBlocked
}
