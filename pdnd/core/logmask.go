package core

import "net/netip"

// MaskIP 把来源 IP 截成网段的写法：IPv4 留 /24，IPv6 留 /48；无效地址返回空串。
//
// 节点日志里的来源地址只许以这个粒度出现（与面板 ratelimit.ByIPPrefix 的聚合粒度一致）：
// 网段足够判断「是同一批扫描器」还是「某个用户所在的运营商」，又不在本机日志里留下用户的完整 IP。
// 放在 core 是因为内核（kernel/base.MaskRemoteAddr）和编排层（node 不 import kernel）都要用同一个口径。
func MaskIP(ip netip.Addr) string {
	if !ip.IsValid() {
		return ""
	}
	ip = ip.Unmap()
	bits := 48
	if ip.Is4() {
		bits = 24
	}
	prefix, err := ip.WithZone("").Prefix(bits)
	if err != nil {
		return ""
	}
	return prefix.String()
}
