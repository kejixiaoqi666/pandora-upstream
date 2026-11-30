package core

import (
	"net/netip"
	"syscall"
)

// localRoutePrefixes 读本地路由表（table local）里 RTN_LOCAL 类型的路由：内核把打到这些前缀的包当本机包收下。
// 网卡上的每个地址都在里面（主机路由），另有 `ip route add local 198.51.100.0/24 dev lo` 这类 AnyIP 整段，
// 它们不在网卡地址表里。只看 table local：策略路由表里的 local 路由（如 TPROXY 的 `local 0.0.0.0/0 table 100`）
// 只对打了标记的包生效，算进来会把所有目标都当成本机。
func localRoutePrefixes() ([]netip.Prefix, error) {
	rib, err := syscall.NetlinkRIB(syscall.RTM_GETROUTE, syscall.AF_UNSPEC)
	if err != nil {
		return nil, err
	}
	msgs, err := syscall.ParseNetlinkMessage(rib)
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for i := range msgs {
		m := &msgs[i]
		// rtmsg：family、dst_len、src_len、tos、table、protocol、scope、type、flags
		if m.Header.Type != syscall.RTM_NEWROUTE || len(m.Data) < syscall.SizeofRtMsg {
			continue
		}
		family, bits, table, kind := m.Data[0], int(m.Data[1]), m.Data[4], m.Data[7]
		if table != syscall.RT_TABLE_LOCAL || kind != syscall.RTN_LOCAL {
			continue
		}
		var addr netip.Addr
		switch family {
		case syscall.AF_INET:
			addr = netip.IPv4Unspecified()
		case syscall.AF_INET6:
			addr = netip.IPv6Unspecified()
		default:
			continue
		}
		attrs, err := syscall.ParseNetlinkRouteAttr(m)
		if err != nil {
			return nil, err
		}
		for _, a := range attrs {
			if a.Attr.Type == syscall.RTA_DST {
				if dst, ok := netip.AddrFromSlice(a.Value); ok && dst.BitLen() == addr.BitLen() {
					addr = dst
				}
			}
		}
		// 没有 RTA_DST 是缺省路由（0/0）：真有 `local default` 时所有目标都是本机，照收
		if p, err := addr.Prefix(bits); err == nil {
			out = append(out, p)
		}
	}
	return out, nil
}
