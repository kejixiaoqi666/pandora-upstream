package core

import (
	"context"
	"errors"
	"net/netip"
	"syscall"
)

// ErrNonPublicTarget 是 PublicDialControl 拒绝建连时的错误。
var ErrNonPublicTarget = errors.New("拨号目标不是公网地址")

// nonPublicPrefixes 是 netip 自带判断（回环、私网、链路本地、组播、未指定）之外，同样不该从面板配置拨到的网段。
var nonPublicPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // 「本网络」
	netip.MustParsePrefix("100.64.0.0/10"), // 运营商级 NAT 共享地址；有云厂商的元数据服务在这一段
	netip.MustParsePrefix("192.0.0.0/24"),  // IETF 协议分配
	netip.MustParsePrefix("198.18.0.0/15"), // 网络基准测试
	netip.MustParsePrefix("240.0.0.0/4"),   // 保留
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

// PublicDialControl 用作 net.Dialer 的 ControlContext，只放行公网目标。
//
// 面板下发、由节点主动去连的目标（REALITY 目标站自测、fless 内部链的入口拨 owner）都用它，
// 免得面板配置把节点当成探测本机端口与所在内网的跳板。它在 DNS 解析之后、真正建连之前逐个检查解析出的 IP，
// 域名临时解析到内网（DNS rebinding）也拦得住。用户代理流量的出站不走这里。
func PublicDialControl(_ context.Context, _, address string, _ syscall.RawConn) error {
	endpoint, err := netip.ParseAddrPort(address)
	if err != nil || !IsPublicAddr(endpoint.Addr()) {
		return ErrNonPublicTarget
	}
	return nil
}
