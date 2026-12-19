package service

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"time"
)

// 动态地址的服务器（家宽）填了 ddns_host 后，自家基础设施的 IP 按域名现解析，不信接入时记下的旧 IP。
// 解析结果在进程内缓存几分钟：豁免名单每次读都会走这里，不能每次都打 DNS；解析失败退回库里记的地址。
const (
	ddnsCacheTTL    = 5 * time.Minute
	ddnsLookupLimit = 3 * time.Second
)

type ddnsEntry struct {
	addrs []netip.Addr
	exp   time.Time
}

type ddnsCache struct {
	mu sync.Mutex
	m  map[string]ddnsEntry
}

// resolveDDNS 返回域名当前解析到的地址；解析失败或为空返回 nil（调用方退回库里的地址）。
// 失败的结果也缓存，免得域名挂了以后每次读名单都等满超时。
func (s *Service) resolveDDNS(ctx context.Context, host string) []netip.Addr {
	now := s.now()
	s.ddns.mu.Lock()
	if e, ok := s.ddns.m[host]; ok && now.Before(e.exp) {
		s.ddns.mu.Unlock()
		return e.addrs
	}
	s.ddns.mu.Unlock()

	lookup := s.lookupIP
	if lookup == nil {
		lookup = func(ctx context.Context, h string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, ddnsLookupLimit)
	defer cancel()
	addrs, err := lookup(ctx, host)
	if err != nil {
		addrs = nil
	}
	for i := range addrs {
		addrs[i] = addrs[i].Unmap()
	}

	s.ddns.mu.Lock()
	if s.ddns.m == nil || len(s.ddns.m) > 1024 {
		s.ddns.m = map[string]ddnsEntry{}
	}
	s.ddns.m[host] = ddnsEntry{addrs: addrs, exp: now.Add(ddnsCacheTTL)}
	s.ddns.mu.Unlock()
	return addrs
}

// infraAddrs 列出自家服务器当前的公网地址：填了 DDNS 域名的按域名解析，解析不出来才用库里记的；其余用库里记的。
// fallback 为假时，DDNS 解析不出来的服务器整台不列：库里记的是接入时的旧 IP，可能已经换给了别人。
func (s *Service) infraAddrs(ctx context.Context, fallback bool) ([]string, error) {
	rows, err := s.repo.ServerPublicAddrs(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, r := range rows {
		if r.DDNSHost != "" {
			if addrs := s.resolveDDNS(ctx, r.DDNSHost); len(addrs) > 0 {
				for _, a := range addrs {
					out = append(out, a.String())
				}
				continue
			}
			if !fallback {
				continue
			}
		}
		if r.IPv4 != "" {
			out = append(out, r.IPv4)
		}
		if r.IPv6 != "" {
			out = append(out, r.IPv6)
		}
	}
	return out, nil
}
