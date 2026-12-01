package kernel

// SS UDP 会话按首包目标选出站、建上游；之后发往别的目标的包，在目标变化时按该目标
// 再查一次路由，出站 tag 与会话的上游不一致（含 block）就丢这个包，不改会话的上游。
// 同一目标连续发包只查第一次（routedDest 缓存最近一个通过检查的目标）。查询用底座的
// selectUDPRoute（udp_route_guard.go）；会话会被读循环与慢路径 worker 同时用，所以自带锁，
// 不用 hy2 / TUIC 那份单 goroutine 的 udpRouteGuard。

import (
	"net/netip"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
)

// ssUDPTarget 把解出的目标转成 Socksaddr：IP 目标直接用 IP（不经字符串、不分配），域名目标用 Domain。
// UDP 路径解目标用 parseSSAddr，IP 目标不带 Host，一律经它取目标。
func ssUDPTarget(dest vlessDestination) M.Socksaddr {
	if dest.IP.IsValid() {
		return M.SocksaddrFrom(dest.IP, dest.Port)
	}
	return M.ParseSocksaddrHostPort(dest.Domain, dest.Port)
}

// udpRouteMeta 是 SS UDP 包发往 dest 时的路由元数据（建上游与按目标复查共用）。
func (h *ssUDPHub) udpRouteMeta(dest vlessDestination, client netip.AddrPort) route.Meta {
	return route.Meta{
		Domain: dest.Domain, IP: dest.IP, Port: dest.Port,
		Network: "udp", Protocol: h.udpProto,
		SourceIP: client.Addr(), SourcePort: client.Port(),
	}
}

// routeAllows 报告发往 dest 的包 payload 能否走本会话的上游。会话建立时数据面不支持查询
// （routeOK 为 false）就不查。
//
// 读循环所有用户共用，不能等 DNS：域名目标比到 IP 类规则时只查缓存（ruleResolver.Peek）。缓存里没有就报
// pending，这个包丢掉（同「解析期间到的包丢掉」）；Peek 已在后台发起解析（与这个包最后走哪个出站无关），
// 缓存热了之后到的包照常复查。Peek 的后台解析有全局在途上限，满了不发起、照样报没命中：这时包也按 pending
// 丢，不当「解析失败、IP 规则不命中」放行，否则刷满名额就能绕过「IP 段 → 拦截」。在 IP 类规则之前就命中的
// 包不解析、不受影响。嗅探相关的几次查询（会话按嗅探定下来的出站、新目标首包的 QUIC 嗅探）同样只查缓存。
//
// routed 是发包要用的分流解析（没解析为 nil）：直连只发往分流判过的地址，不再另查 DNS。
func (s *ssUDPSession) routeAllows(dest vlessDestination, payload []byte) (routed *outbound.Routed, allow, pending bool) {
	if !s.routeOK {
		return nil, true, false
	}
	target := ssUDPTarget(dest)
	s.mu.Lock()
	same, via := target == s.routedDest, s.routedVia
	sniffing := s.routeSniff
	routeTag := s.routeTag
	s.mu.Unlock()
	peek := func(host string) []netip.Addr {
		addrs, ok := ruleResolver.Peek("ip", host, s.coreUser.ID)
		pending = pending || !ok
		return addrs
	}
	if sniffing != nil {
		// 上游按需嗅探：定下来之前发往别的目标的包先丢，定下来后按实际走的出站比（理由见 udpRouteGuard.allows）。
		// 按嗅探后的 meta 复算会话的出站同样在共用读循环里，只查缓存（peek），没命中按 pending 丢。首包目标照常
		// 交给包装、不带解析，定下来后 routedVia 换成包装交回的那份：包装按嗅探后那次分流的解析发。有那份时复算
		// 会话的出站直接用它（不 Peek），没有（那次没解析）才只查缓存。
		if smeta, smVia, settled := sniffing.routedMeta(); settled {
			if smVia == nil {
				smeta.ResolveIP = peek
			}
			tag, _, ok := selectUDPRoute(outbound.WithRouted(s.ctx, smVia), s.hub.udpPlane, smeta)
			if ok && !pending {
				s.mu.Lock()
				s.routeTag, s.routeSniff, s.routedVia = tag, nil, smVia
				s.mu.Unlock()
				sniffing, routeTag, via = nil, tag, smVia
			}
		}
		if sniffing != nil { // 还在嗅探，或会话的出站还定不下来
			if same {
				return nil, true, false
			}
			return nil, false, pending
		}
	}
	if same {
		return via, true, false
	}
	meta := s.hub.udpRouteMeta(dest, s.clientAddr())
	meta.ResolveIP = peek
	routed, ok := udpRouteMatches(s.ctx, s.hub.udpPlane, meta, payload, routeTag)
	if pending {
		return nil, false, true
	}
	if !ok {
		return nil, false, false
	}
	s.mu.Lock()
	s.routedDest, s.routedVia = target, routed
	s.mu.Unlock()
	return routed, true, false
}
