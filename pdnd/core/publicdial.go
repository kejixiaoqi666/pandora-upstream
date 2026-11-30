package core

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"syscall"
	"time"
)

// ErrNonPublicTarget 是 PublicDialControl 拒绝建连时的错误。
var ErrNonPublicTarget = errors.New("拨号目标不是公网地址")

// ErrLocalTarget 是拨到本机时的错误：PublicDialControl 预检到本机地址（网卡上的地址，含节点自己的公网 IP；
// 本地路由表里 local 路由接下的前缀），或 DialPublic 连上后发现本端是回环、或本端 IP 等于对端 IP。
var ErrLocalTarget = errors.New("拨号目标是本机地址")

// nonPublicPrefixes 是 netip 自带判断（回环、私网、链路本地、组播、未指定）之外，同样不该从面板配置拨到的网段。
// 与面板 panel/internal/pkg/safehttp 的 blockedPrefixes 同一张表（两端各写一份，见 cross-module-contracts.md）。
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),      // 「本网络」
	netip.MustParsePrefix("100.64.0.0/10"),  // 运营商级 NAT 共享地址；有云厂商的元数据服务在这一段
	netip.MustParsePrefix("192.0.0.0/24"),   // IETF 协议分配
	netip.MustParsePrefix("198.18.0.0/15"),  // 网络基准测试
	netip.MustParsePrefix("240.0.0.0/4"),    // 保留
	netip.MustParsePrefix("::/96"),          // IPv4 兼容地址（已废弃），地址里嵌着 IPv4
	netip.MustParsePrefix("fec0::/10"),      // 站点本地（已废弃），有的内网还在用
	netip.MustParsePrefix("64:ff9b::/96"),   // NAT64，可映射到任意 IPv4（含内网与元数据地址）
	netip.MustParsePrefix("64:ff9b:1::/48"), // 本地 NAT64（RFC 8215）
	netip.MustParsePrefix("2002::/16"),      // 6to4，地址里嵌着 IPv4
	netip.MustParsePrefix("2001::/32"),      // Teredo，地址里嵌着 IPv4
}

// IsPublicAddr 判断地址是不是公网单播地址（IPv4 映射的 IPv6 按 IPv4 判断）。
func IsPublicAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() {
		return false
	}
	for _, p := range nonPublicPrefixes {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// PublicDialControl 用作 net.Dialer 的 ControlContext，只放行公网目标，且不是本机地址。
//
// 面板下发、由节点主动去连的目标（REALITY 的 dest 与目标站自测、fless 内部链的入口拨 owner）都经 DialPublic 用它，
// 免得面板配置把节点当成探测本机端口与所在内网的跳板。它在 DNS 解析之后、真正建连之前逐个检查解析出的 IP，
// 域名临时解析到内网（DNS rebinding）也拦得住。本机地址同样拒：连过去就是本机，只听 0.0.0.0、
// 只靠云安全组挡外网的服务都连得到。本机地址是网卡上的地址（节点自己的公网 IP 或解析到它的域名），
// 加上 Linux 本地路由表里 local 路由接下的前缀
// （AnyIP，如 `ip route add local 198.51.100.0/24 dev lo`、`ip -6 route add local 2001:db8::/64 dev lo`，
// 给代理配地址池的常见做法，这些地址不在网卡上）。用户代理流量的出站不走这里。
func PublicDialControl(_ context.Context, _, address string, _ syscall.RawConn) error {
	endpoint, err := netip.ParseAddrPort(address)
	if err != nil || !IsPublicAddr(endpoint.Addr()) {
		return ErrNonPublicTarget
	}
	if isLocalAddr(endpoint.Addr()) {
		return ErrLocalTarget
	}
	return nil
}

// DialPublic 是挂着 PublicDialControl 的拨号（d 的 ControlContext 被换掉），连上后再兜底核对一次（dialNotSelf）。
// 预检的本机地址有 5 秒缓存，这期间新加的地址、新加的 local 路由会漏过；其他系统不读路由表，local 路由整个漏过。
//
// 云上 1:1 NAT 经网关绕回本机的连接，本端是内网地址、对端是公网地址，两道都认不出来（节点不知道自己的
// 映射关系），靠的是 dest 填公网站点这条面板规则。
func DialPublic(ctx context.Context, d net.Dialer, network, address string) (net.Conn, error) {
	d.ControlContext = PublicDialControl
	return dialNotSelf(ctx, d, network, address)
}

// dialNotSelf 是 DialPublic 去掉预检的那一半，单独拿出来让测试在回环上（不用 root）验连后核对。两条：
//   - 本端是回环就拒：目标是公网地址，正常出网不会用回环做源地址；用了就是内核把它当本机包收下了
//     （如 `local … dev lo src 127.0.0.1`，或 IPv6 的 local 路由而别的网卡上没有全局地址时选了 ::1）。
//   - 本端 IP 等于对端 IP 就拒：IPv4 不带 src 的 local 路由，内核选的源地址就是目标本身。
//
// IPv6 按 RFC 6724 只从网卡上已配的地址里选源地址，别的网卡上有全局地址时，连到 IPv6 local 路由的本端是那个
// 地址，这两条都认不出，只能靠预检读路由表。拒了就带 RST 关掉（SO_LINGER 0），节点这边不留 TIME_WAIT；
// 对端服务仍会看到一次建连，收不到数据。
func dialNotSelf(ctx context.Context, d net.Dialer, network, address string) (net.Conn, error) {
	conn, err := d.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	local, remote := addrIP(conn.LocalAddr()), addrIP(conn.RemoteAddr())
	if local.IsValid() && (local.IsLoopback() || local == remote) {
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.SetLinger(0)
		}
		_ = conn.Close()
		return nil, &net.OpError{Op: "dial", Net: network, Source: conn.LocalAddr(), Addr: conn.RemoteAddr(), Err: ErrLocalTarget}
	}
	return conn, nil
}

func addrIP(a net.Addr) netip.Addr {
	if a == nil {
		return netip.Addr{}
	}
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap().WithZone("")
}

// 本机地址每次拨号都现查要走两趟 netlink（REALITY 每次握手都拨 dest），所以缓存，过期后在下一次拨号时刷新。
// 网卡地址或路由表有一样查失败就整份沿用上一份、下一次拨号再查：拿不到不能让所有 REALITY 握手都失败。
const localAddrsTTL = 5 * time.Second

var localAddrs struct {
	mu       sync.Mutex
	at       time.Time
	set      map[netip.Addr]struct{} // 网卡地址与本地路由里的主机路由
	prefixes []netip.Prefix          // 本地路由里比主机路由宽的前缀（AnyIP 整段）
}

// interfaceAddrs、localRoutes 只为测试换掉（CI 不以 root 跑，没法往网卡上加地址、加路由）。
var (
	interfaceAddrs = net.InterfaceAddrs
	localRoutes    = localRoutePrefixes
)

func isLocalAddr(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	localAddrs.mu.Lock()
	defer localAddrs.mu.Unlock()
	if now := time.Now(); now.Sub(localAddrs.at) >= localAddrsTTL {
		if set, prefixes, err := loadLocalAddrs(); err == nil {
			localAddrs.set, localAddrs.prefixes, localAddrs.at = set, prefixes, now
		}
	}
	if _, local := localAddrs.set[a]; local {
		return true
	}
	for _, p := range localAddrs.prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

func loadLocalAddrs() (map[netip.Addr]struct{}, []netip.Prefix, error) {
	addrs, err := interfaceAddrs()
	if err != nil {
		return nil, nil, err
	}
	routes, err := localRoutes()
	if err != nil {
		return nil, nil, err
	}
	set := make(map[netip.Addr]struct{}, len(addrs)+len(routes))
	for _, addr := range addrs {
		if prefix, err := netip.ParsePrefix(addr.String()); err == nil {
			set[prefix.Addr().Unmap().WithZone("")] = struct{}{}
		}
	}
	var prefixes []netip.Prefix
	for _, p := range routes {
		if p.IsSingleIP() {
			set[p.Addr()] = struct{}{}
		} else {
			prefixes = append(prefixes, p.Masked())
		}
	}
	return set, prefixes, nil
}

// PublicOrLoopbackDialControl 同 PublicDialControl，另放行回环地址：给回落站点、ShadowTLS 握手站点这类
// 「公网站点或本机反代」都合理的目标用，与面板（10-07）的口径一致：REALITY 的 dest 只许公网，回落可以是公网或本机回环。
func PublicOrLoopbackDialControl(_ context.Context, _, address string, _ syscall.RawConn) error {
	endpoint, err := netip.ParseAddrPort(address)
	if err != nil || !IsPublicOrLoopbackAddr(endpoint.Addr()) {
		return ErrNonPublicTarget
	}
	return nil
}

// IsPublicOrLoopbackAddr 是 IsPublicAddr 再加回环地址。
func IsPublicOrLoopbackAddr(a netip.Addr) bool {
	return IsPublicAddr(a) || a.Unmap().IsLoopback()
}
