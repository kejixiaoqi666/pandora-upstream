package kernel

// proxy_protocol.from 里的主机名（可信前置用 DDNS 时 IP 会变）。
//
// defense.json 的 proxy_protocol.from 每一项可以是单个地址、网段，或一个主机名。主机名在这里定时解析
// （A 与 AAAA），解析出的地址按整地址网段（/32、/128）并入可信前置：读 PROXY 头、视为 Infrastructure、
// 内核防火墙的放行名单都一起看（proxyProtocolPrefixes）。
//
// 约定：
//   - 只接受具体主机名，不接受通配符（*.example.com）：DNS 无法枚举子域名，按来源地址反查（PTR）又可以被
//     任意伪造，两条路都给不出可信的地址集合。要信任一组机器，写网段或逐个写主机名。
//   - 某个主机名这一轮解析失败或解析为空，保留它上一次的结果（前置换 IP 时 DNS 抖一下不至于把整条线断掉）；
//     主机名从配置里删掉后，它的结果随下一轮解析一起清掉。
//   - 解析在 WatchDefenseConfig 的协程里做：配置加载成功后立刻解析一次，之后每 hostResolveInterval 一次；
//     单个主机名限时 hostResolveTimeout，不阻塞连接的 accept。

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	hostResolveInterval = 30 * time.Second
	hostResolveTimeout  = 5 * time.Second
)

// lookupNetIP 可在测试里替换。
var lookupNetIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

var (
	ppHostMu       sync.Mutex
	ppHostLast     = map[string][]netip.Prefix{} // 主机名 → 上一次成功解析的结果
	ppHostResolved atomic.Pointer[[]netip.Prefix]
)

// validTrustHostname 判断一项配置是不是可接受的主机名：字母数字与连字符组成的标签，至少两级，不含通配符。
func validTrustHostname(s string) bool {
	s = strings.TrimSuffix(s, ".")
	if len(s) == 0 || len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	labels := strings.Split(s, ".")
	// 顶级标签必须含字母：写错的 IPv4（如 300.1.1.1）不能被当成主机名放过。
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

// resolvedProxyProtocolHosts 返回主机名当前解析出的可信前置网段（只读，不要修改）。
func resolvedProxyProtocolHosts() []netip.Prefix {
	if p := ppHostResolved.Load(); p != nil {
		return *p
	}
	return nil
}

// proxyProtocolPrefixes 是可信前置的全部网段：配置里写的地址与网段，加主机名的解析结果。
func proxyProtocolPrefixes(cfg *DefenseConfig) []netip.Prefix {
	hosts := resolvedProxyProtocolHosts()
	if len(hosts) == 0 {
		return cfg.ProxyProtocolFrom
	}
	if len(cfg.ProxyProtocolFrom) == 0 {
		return hosts
	}
	return append(slices.Clip(cfg.ProxyProtocolFrom), hosts...)
}

// resolveProxyProtocolHosts 解析一遍主机名并原子替换结果，返回解析失败（沿用上次结果）的主机名。
func resolveProxyProtocolHosts(ctx context.Context, hosts []string) (failed []string) {
	ppHostMu.Lock()
	defer ppHostMu.Unlock()
	next := make(map[string][]netip.Prefix, len(hosts))
	for _, h := range hosts {
		if _, dup := next[h]; dup {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, hostResolveTimeout)
		addrs, err := lookupNetIP(rctx, h)
		cancel()
		var ps []netip.Prefix
		for _, a := range addrs {
			a = a.Unmap().WithZone("")
			if a.IsValid() {
				ps = append(ps, netip.PrefixFrom(a, a.BitLen()))
			}
		}
		if err != nil || len(ps) == 0 {
			failed = append(failed, h)
			ps = ppHostLast[h]
		}
		next[h] = ps
	}
	ppHostLast = next
	var all []netip.Prefix
	for _, ps := range next {
		all = append(all, ps...)
	}
	slices.SortFunc(all, func(a, b netip.Prefix) int { return a.Addr().Compare(b.Addr()) })
	all = slices.Compact(all)
	ppHostResolved.Store(&all)
	return failed
}
