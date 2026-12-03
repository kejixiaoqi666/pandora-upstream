package core

import (
	"context"
	"errors"
	"log/slog"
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

// IsPublicAddr 判断地址是不是公网单播地址（IPv4 映射的 IPv6 按 IPv4 判断）。带 zone 的 IPv6 去 zone 再判：
// netip.Prefix.Contains 对带 zone 的地址一律不命中，不去掉的话 2002:a00:1::%eth0 这类 6to4、Teredo、NAT64 地址
// 比不中 nonPublicPrefixes、会判成公网。zone 只选网卡、地址不变。
func IsPublicAddr(a netip.Addr) bool {
	a = a.WithZone("").Unmap()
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
// 刷新在锁外做：路由表要整份 dump（NetlinkRIB 不能按表过滤），带全表 BGP 的机器上一次上百毫秒，
// 已经有一份的拨号先用旧的、不等；一份都还没有的才等这次加载完。同一时刻只有一个在加载。
//
// 加载失败不改成拒绝（netlink 一出问题所有 REALITY 握手都会失败），而是沿用上一份；还没有上一份、只是路由表
// 读不到时，先存网卡地址那份。失败不算刷新过，下一次拨号再查；按 localAddrsWarnEvery 限频记一条 warn，
// 免得预检悄悄降级（只剩连后核对兜底）。
const (
	localAddrsTTL       = 5 * time.Second
	localAddrsWarnEvery = time.Minute
)

// localSnapshot 是一份本机地址：网卡地址与本地路由里的主机路由放 set，比主机路由宽的前缀（AnyIP 整段）放 prefixes。
type localSnapshot struct {
	set      map[netip.Addr]struct{}
	prefixes []netip.Prefix
}

func (s *localSnapshot) contains(a netip.Addr) bool {
	if s == nil {
		return false
	}
	if _, ok := s.set[a]; ok {
		return true
	}
	for _, p := range s.prefixes {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

var localAddrs struct {
	mu       sync.Mutex
	snap     *localSnapshot
	at       time.Time     // 上次完整加载成功的时刻
	loading  chan struct{} // 有人在锁外加载时非 nil，加载完关闭
	warnedAt time.Time
}

// interfaceAddrs、localRoutes 只为测试换掉（CI 不以 root 跑，没法往网卡上加地址、加路由）。
var (
	interfaceAddrs = net.InterfaceAddrs
	localRoutes    = localRoutePrefixes
)

func isLocalAddr(a netip.Addr) bool {
	return currentLocalAddrs().contains(a.Unmap().WithZone(""))
}

func currentLocalAddrs() *localSnapshot {
	l := &localAddrs
	l.mu.Lock()
	if time.Since(l.at) < localAddrsTTL {
		snap := l.snap
		l.mu.Unlock()
		return snap
	}
	if wait := l.loading; wait != nil {
		snap := l.snap
		l.mu.Unlock()
		if snap != nil {
			return snap
		}
		<-wait
		l.mu.Lock()
		snap = l.snap
		l.mu.Unlock()
		return snap
	}
	done := make(chan struct{})
	l.loading = done
	l.mu.Unlock()

	loaded, err := loadLocalAddrs()

	l.mu.Lock()
	switch {
	case err == nil:
		l.snap, l.at = loaded, time.Now()
	case loaded != nil && l.snap == nil:
		l.snap = loaded
	}
	snap, warn := l.snap, err != nil && time.Since(l.warnedAt) >= localAddrsWarnEvery
	if warn {
		l.warnedAt = time.Now()
	}
	l.loading = nil
	close(done)
	l.mu.Unlock()
	if warn {
		using := "上一份"
		switch snap {
		case nil:
			using = "空集合（只剩连后核对）"
		case loaded:
			using = "只有网卡地址"
		}
		slog.Warn("读本机地址失败，只连公网的预检暂用"+using+"，下次拨号再查", "err", err)
	}
	return snap
}

// loadLocalAddrs 读网卡地址与本地路由。网卡地址读到、路由表读不到时，返回只有网卡地址的一份和错误。
func loadLocalAddrs() (*localSnapshot, error) {
	addrs, err := interfaceAddrs()
	if err != nil {
		return nil, err
	}
	snap := &localSnapshot{set: make(map[netip.Addr]struct{}, len(addrs))}
	for _, addr := range addrs {
		if prefix, err := netip.ParsePrefix(addr.String()); err == nil {
			snap.set[prefix.Addr().Unmap().WithZone("")] = struct{}{}
		}
	}
	routes, err := localRoutes()
	if err != nil {
		return snap, err
	}
	for _, p := range routes {
		if p.IsSingleIP() {
			snap.set[p.Addr()] = struct{}{}
		} else {
			snap.prefixes = append(snap.prefixes, p.Masked())
		}
	}
	return snap, nil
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
