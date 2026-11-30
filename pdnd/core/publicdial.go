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

// ErrLocalTarget 是 PublicDialControl 拒绝拨本机网卡上的地址（含节点自己的公网 IP）时的错误。
var ErrLocalTarget = errors.New("拨号目标是本机网卡上的地址")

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

// PublicDialControl 用作 net.Dialer 的 ControlContext，只放行公网目标，且不是本机网卡上的地址。
//
// 面板下发、由节点主动去连的目标（REALITY 的 dest 与目标站自测、fless 内部链的入口拨 owner）都用它，
// 免得面板配置把节点当成探测本机端口与所在内网的跳板。它在 DNS 解析之后、真正建连之前逐个检查解析出的 IP，
// 域名临时解析到内网（DNS rebinding）也拦得住。节点自己的公网 IP（或解析到它的域名）同样拒：连过去就是本机，
// 只听 0.0.0.0、只靠云安全组挡外网的服务都连得到。用户代理流量的出站不走这里。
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

// 本机网卡上的地址，每次拨号都现查要走一趟 netlink（REALITY 每次握手都拨 dest），所以缓存，过期后在下一次
// 拨号时刷新。查失败时沿用上一份、下一次拨号再查：拿不到地址表不能让所有 REALITY 握手都失败。
const localAddrsTTL = 5 * time.Second

var localAddrs struct {
	mu  sync.Mutex
	at  time.Time
	set map[netip.Addr]struct{}
}

// interfaceAddrs 只为测试换掉（CI 不以 root 跑，没法往网卡上加地址）。
var interfaceAddrs = net.InterfaceAddrs

func isLocalAddr(a netip.Addr) bool {
	a = a.Unmap()
	localAddrs.mu.Lock()
	defer localAddrs.mu.Unlock()
	if now := time.Now(); now.Sub(localAddrs.at) >= localAddrsTTL {
		if addrs, err := interfaceAddrs(); err == nil {
			set := make(map[netip.Addr]struct{}, len(addrs))
			for _, addr := range addrs {
				if prefix, err := netip.ParsePrefix(addr.String()); err == nil {
					set[prefix.Addr().Unmap().WithZone("")] = struct{}{}
				}
			}
			localAddrs.set, localAddrs.at = set, now
		}
	}
	_, local := localAddrs.set[a.WithZone("")]
	return local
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
