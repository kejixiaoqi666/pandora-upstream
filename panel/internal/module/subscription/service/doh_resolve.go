package service

// 私有 DoH 的域名条目：伪装域名表里的地址可以写域名（自家 DDNS），DoH 回答时现解析成 IP。
// 解析懒触发（有人问才查）、同一域名至多每秒查一次系统解析器；解析失败沿用上一次的结果，所以 DDNS 短暂不可用不会让订阅断。

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"time"
)

const (
	// coverResolveTTL 是域名条目解析结果的复用时间：入口 IP 变了，DoH 最迟这么久后答新地址。
	coverResolveTTL = time.Second
	// coverResolveTimeout 是一次解析的上限。
	coverResolveTimeout = 2 * time.Second
	// dohTTLDomain 是域名条目答案的缓存秒数：比普通条目短，客户端才能较快跟上入口 IP 的变化。
	dohTTLDomain = 30
	// coverResolveMax 限制进程内记住的域名数（条目来自后台登记，正常只有个位数）。
	coverResolveMax = 256
)

type hostEntry struct {
	addrs      []netip.Addr
	at         time.Time
	refreshing bool
}

// hostResolver 零值可用；lookup 为空时用系统解析器，测试里换成桩。
type hostResolver struct {
	mu     sync.Mutex
	m      map[string]*hostEntry
	lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

// resolve 返回域名当前的地址。到期且没人在刷新时由本次调用刷新；别人正在刷新时直接用旧结果，不排队。
func (r *hostResolver) resolve(ctx context.Context, host string, now time.Time) []netip.Addr {
	r.mu.Lock()
	if r.m == nil || len(r.m) >= coverResolveMax {
		r.m = map[string]*hostEntry{}
	}
	e := r.m[host]
	if e == nil {
		e = &hostEntry{}
		r.m[host] = e
	}
	if e.refreshing || (!e.at.IsZero() && now.Sub(e.at) < coverResolveTTL) {
		out := e.addrs
		r.mu.Unlock()
		return out
	}
	e.refreshing = true
	r.mu.Unlock()

	lookup := r.lookup
	if lookup == nil {
		lookup = func(ctx context.Context, h string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		}
	}
	lctx, cancel := context.WithTimeout(ctx, coverResolveTimeout)
	addrs, err := lookup(lctx, host)
	cancel()
	for i := range addrs {
		addrs[i] = addrs[i].Unmap()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	e.refreshing = false
	e.at = now
	if err == nil && len(addrs) > 0 {
		e.addrs = addrs
	}
	return e.addrs
}

// coverAnswers 把伪装域名表展开成 DoH 答案：伪装域名 → 地址列表。hit 非空时只答其中的伪装域名
// （订阅自己线路命中的），为空答全表（站点级密钥）。地址是域名的条目现解析，并把它的伪装域名记进 short（答案 TTL 取短）。
func (s *Service) coverAnswers(ctx context.Context, covers map[string]string, hit map[string]struct{}) (byName map[string][]netip.Addr, short map[string]bool) {
	byName = make(map[string][]netip.Addr, len(covers))
	short = map[string]bool{}
	now := s.clock()
	for addr, cover := range covers {
		if hit != nil {
			if _, ok := hit[cover]; !ok {
				continue
			}
		}
		if a, err := netip.ParseAddr(addr); err == nil {
			byName[cover] = appendAddr(byName[cover], a)
			continue
		}
		short[cover] = true
		if _, ok := byName[cover]; !ok {
			byName[cover] = nil
		}
		for _, a := range s.hosts.resolve(ctx, addr, now) {
			byName[cover] = appendAddr(byName[cover], a)
		}
	}
	return byName, short
}
