package outbound

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"time"
)

// 域名解析的缓存层。原来每条连接都直接调 net.DefaultResolver：同一个域名每秒几百次
// 系统解析，上游 DNS 慢或挂掉时每条新连接都要等满 resolv.conf 的超时（缺省 5 秒 × 2 次）
// 才失败，已经解析过的域名也一样连不上。这里做的和 mihomo / sing-box / xray 的 DNS
// 缓存同一件事：
//   - 正向缓存 dnsPositiveTTL：标准库不交出记录 TTL，按固定时长缓存；CDN 换地址时
//     旧地址仍可用，一分钟的滞后对代理无害。
//   - 负向缓存 dnsNegativeTTL：NXDOMAIN、解析失败几秒内不重复打上游。
//   - 同名并发合并：同一个键同时只有一次上游解析，其余等结果。
//   - 总超时 dnsLookupTimeout：DNS 不应答时快速失败，而不是占着连接等满系统超时。
//   - 解析失败时在 dnsStaleFor 内沿用过期结果：上游 DNS 短暂挂掉，常去的站点照连。
const (
	dnsPositiveTTL   = time.Minute
	dnsNegativeTTL   = 5 * time.Second
	dnsStaleFor      = 10 * time.Minute
	dnsLookupTimeout = 5 * time.Second
	// dnsMaxEntries 封住缓存大小：满了先清过期的，再随手淘汰一批。
	dnsMaxEntries = 8192
	// dnsMaxPeekInflight 封住 Peek 在后台同时发起的解析数（全进程，所有键合计）。Peek 的调用方不等结果，
	// 一个包就能触发一次解析：不设上限的话，一个用户发往一串不同域名，上游 DNS 卡住时每个名字都占一个
	// goroutine 和一个 socket 直到超时。dnsMaxEntries 只封住已经解析完的，dnsLookupTimeout 只封住存活时间。
	dnsMaxPeekInflight = 256
	// dnsPeekPerOwnerDiv：一个发起者（Peek 的 owner，SS 传用户号）至多占全进程名额的 1/4（同 hy2 下行批量名额的
	// 每用户份额 hy2DownlinkBatchPerUser）。不分份额时一个用户发往一串不同域名、上游卡住，就能把 256 个名额全占满，
	// 别的用户发往新域名的包在这几秒里一次解析都发不起来；分了之后占满全局要 4 个用户一起。
	dnsPeekPerOwnerDiv = 4
)

type dnsEntry struct {
	addrs []netip.Addr
	err   error
	// expires 之前直接用这条；之后再问一次上游。
	expires time.Time
	// staleUntil：上游解析失败时，addrs 在此之前仍可沿用（成功解析时刻 + TTL + dnsStaleFor）。
	staleUntil time.Time
}

type dnsCall struct {
	done  chan struct{}
	addrs []netip.Addr
	err   error
	// peek 为真表示由 Peek 发起，占着 CachedResolver.peeking 与 owner 份额（peekingBy）的各一个名额，解析结束时归还。
	peek  bool
	owner int64
}

// CachedResolver 给任意 Resolver 加上面说的缓存与合并。零值不可用，用 NewCachedResolver。
type CachedResolver struct {
	upstream Resolver
	timeout  time.Duration
	now      func() time.Time

	// maxPeek 是 Peek 后台解析的在途上限（dnsMaxPeekInflight；测试可调小）。
	maxPeek int

	mu        sync.Mutex
	entries   map[string]*dnsEntry
	inflight  map[string]*dnsCall
	peeking   int           // Peek 发起、还没结束的解析数
	peekingBy map[int64]int // 同上，按 owner 分；归零即删
}

// NewCachedResolver 包住 upstream（nil 即系统解析器）。
func NewCachedResolver(upstream Resolver) *CachedResolver {
	if upstream == nil {
		upstream = net.DefaultResolver
	}
	return &CachedResolver{
		upstream:  upstream,
		timeout:   dnsLookupTimeout,
		maxPeek:   dnsMaxPeekInflight,
		now:       time.Now,
		entries:   make(map[string]*dnsEntry),
		inflight:  make(map[string]*dnsCall),
		peekingBy: make(map[int64]int),
	}
}

var systemResolver = NewCachedResolver(nil)

// SystemResolver 是全进程共用的带缓存系统解析器：直连出站、UDP 中继的域名目标与分流的 IP 类规则
// （kernel 的按需解析）都走它，缓存才共享。
func SystemResolver() *CachedResolver { return systemResolver }

// LookupNetIP 实现 Resolver。ctx 只管调用方自己等多久；上游解析用独立的超时，
// 一个客户端中途离开不会让同名等待的其他连接跟着失败。
func (r *CachedResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	key := network + "|" + host
	now := r.now()

	r.mu.Lock()
	if e := r.entries[key]; e != nil && now.Before(e.expires) {
		r.mu.Unlock()
		return cloneAddrs(e.addrs), e.err
	}
	call := r.inflight[key]
	if call == nil {
		call = &dnsCall{done: make(chan struct{})}
		r.inflight[key] = call
		r.mu.Unlock()
		// 另起 goroutine 解析：发起者与后来合并进来的等待者一样，只按自己的 ctx 等（同步调的话发起者要等满
		// r.timeout，它的 ctx 管不住）；解析照常做完、进缓存。
		go r.lookup(ctx, key, network, host, call)
	} else {
		r.mu.Unlock()
	}

	select {
	case <-call.done:
		return cloneAddrs(call.addrs), call.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Peek 只查缓存、不等：有未过期的结果（含负向缓存：解析失败返回空）就返回它与 true；没有返回 false，并在
// 后台发起一次解析（同一个键已在解析中就不再发起，与 LookupNetIP 合并），之后的 Peek 就能命中。给不能等
// DNS 的调用方用（Shadowsocks 的 UDP 读循环是所有用户共用的）。后台解析受 r.timeout 约束。
//
// 后台解析有全局在途上限（maxPeek）：满了就不发起，照样返回 false。调用方必须把 false 当「还不知道」，
// 不能当「解析失败」放行（SS 把这个包丢掉、计 resolve）；名额腾出来之后再到的包会重新发起。
//
// owner 是发起者（SS 传用户号）：一个发起者至多占全进程名额的 1/dnsPeekPerOwnerDiv，用满时只有它发不起新的解析。
func (r *CachedResolver) Peek(network, host string, owner int64) ([]netip.Addr, bool) {
	key := network + "|" + host
	now := r.now()
	r.mu.Lock()
	if e := r.entries[key]; e != nil && now.Before(e.expires) {
		r.mu.Unlock()
		return cloneAddrs(e.addrs), true
	}
	if r.inflight[key] != nil || r.peeking >= r.maxPeek || r.peekingBy[owner] >= max(1, r.maxPeek/dnsPeekPerOwnerDiv) {
		r.mu.Unlock()
		return nil, false
	}
	call := &dnsCall{done: make(chan struct{}), peek: true, owner: owner}
	r.inflight[key] = call
	r.peeking++
	r.peekingBy[owner]++
	r.mu.Unlock()
	go r.lookup(context.Background(), key, network, host, call)
	return nil, false
}

// lookup 做一次上游解析并记进缓存，结束时唤醒等待者。
func (r *CachedResolver) lookup(ctx context.Context, key, network, host string, call *dnsCall) {
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.timeout)
	addrs, err := r.upstream.LookupNetIP(lctx, network, host)
	cancel()
	if err == nil && len(addrs) == 0 {
		err = &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	now := r.now()

	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.inflight, key)
	if call.peek {
		r.peeking--
		if r.peekingBy[call.owner]--; r.peekingBy[call.owner] <= 0 {
			delete(r.peekingBy, call.owner)
		}
	}
	if err != nil {
		// 上游坏了而手里有不太旧的结果：先用着，并在 dnsNegativeTTL 内不再问上游（否则
		// DNS 挂着的时候每条新连接都要先等满解析超时才拿到过期结果）。
		if old := r.entries[key]; old != nil && len(old.addrs) > 0 && now.Before(old.staleUntil) {
			r.store(key, &dnsEntry{addrs: old.addrs, expires: now.Add(dnsNegativeTTL), staleUntil: old.staleUntil})
			call.addrs = old.addrs
			close(call.done)
			return
		}
		r.store(key, &dnsEntry{err: err, expires: now.Add(dnsNegativeTTL)})
		call.err = err
		close(call.done)
		return
	}
	r.store(key, &dnsEntry{addrs: addrs, expires: now.Add(dnsPositiveTTL), staleUntil: now.Add(dnsPositiveTTL + dnsStaleFor)})
	call.addrs = addrs
	close(call.done)
}

// store 写入一条并守住容量。调用方持锁。
func (r *CachedResolver) store(key string, e *dnsEntry) {
	if _, exists := r.entries[key]; !exists && len(r.entries) >= dnsMaxEntries {
		now := r.now()
		for k, old := range r.entries {
			if !now.Before(old.expires) && !now.Before(old.staleUntil) {
				delete(r.entries, k)
			}
		}
		if len(r.entries) >= dnsMaxEntries {
			// 没有可清的过期项：随手淘汰八分之一，map 的遍历顺序本身是随机的。
			drop := dnsMaxEntries / 8
			for k := range r.entries {
				if drop == 0 {
					break
				}
				delete(r.entries, k)
				drop--
			}
		}
	}
	r.entries[key] = e
}

func cloneAddrs(addrs []netip.Addr) []netip.Addr {
	if addrs == nil {
		return nil
	}
	return append([]netip.Addr(nil), addrs...)
}
