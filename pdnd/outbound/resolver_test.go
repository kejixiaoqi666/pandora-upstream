package outbound

import (
	"context"
	"errors"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 可控的上游：计数、可注入失败、可阻塞到放行。
type scriptedUpstream struct {
	calls   atomic.Int64
	mu      sync.Mutex
	fail    error
	block   chan struct{} // 非 nil 时解析阻塞到它关闭或 ctx 结束
	answers map[string][]netip.Addr
}

func (s *scriptedUpstream) LookupNetIP(ctx context.Context, _ string, host string) ([]netip.Addr, error) {
	s.calls.Add(1)
	s.mu.Lock()
	fail, block := s.fail, s.block
	addrs := s.answers[host]
	s.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if fail != nil {
		return nil, fail
	}
	return addrs, nil
}

func newTestResolver(up *scriptedUpstream) (*CachedResolver, *time.Time) {
	r := NewCachedResolver(up)
	now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	r.now = func() time.Time { return now }
	return r, &now
}

var (
	addrA = netip.MustParseAddr("198.51.100.10")
	addrB = netip.MustParseAddr("198.51.100.11")
)

func TestCachedResolverHitsCacheWithinTTL(t *testing.T) {
	up := &scriptedUpstream{answers: map[string][]netip.Addr{"a.example": {addrA}}}
	r, now := newTestResolver(up)
	for i := 0; i < 5; i++ {
		got, err := r.LookupNetIP(context.Background(), "ip", "a.example")
		if err != nil || len(got) != 1 || got[0] != addrA {
			t.Fatalf("第 %d 次：%v %v", i, got, err)
		}
	}
	if n := up.calls.Load(); n != 1 {
		t.Fatalf("TTL 内 5 次解析应只打上游 1 次，实际 %d", n)
	}
	*now = now.Add(dnsPositiveTTL + time.Second)
	if _, err := r.LookupNetIP(context.Background(), "ip", "a.example"); err != nil {
		t.Fatal(err)
	}
	if n := up.calls.Load(); n != 2 {
		t.Fatalf("过期后应再问一次上游，实际 %d", n)
	}
	// 返回的切片是副本：调用方改它不影响缓存。
	got, _ := r.LookupNetIP(context.Background(), "ip", "a.example")
	got[0] = addrB
	again, _ := r.LookupNetIP(context.Background(), "ip", "a.example")
	if again[0] != addrA {
		t.Fatal("缓存里的地址被调用方改掉了")
	}
}

func TestCachedResolverKeyIncludesNetwork(t *testing.T) {
	up := &scriptedUpstream{answers: map[string][]netip.Addr{"a.example": {addrA}}}
	r, _ := newTestResolver(up)
	_, _ = r.LookupNetIP(context.Background(), "ip4", "a.example")
	_, _ = r.LookupNetIP(context.Background(), "ip6", "a.example")
	if n := up.calls.Load(); n != 2 {
		t.Fatalf("ip4 与 ip6 是不同的键，应各打一次上游，实际 %d", n)
	}
}

// 同一个域名同时来 50 条连接：只有一次上游解析，其余等它的结果。
func TestCachedResolverMergesConcurrentLookups(t *testing.T) {
	up := &scriptedUpstream{answers: map[string][]netip.Addr{"a.example": {addrA}}, block: make(chan struct{})}
	r, _ := newTestResolver(up)
	var wg sync.WaitGroup
	results := make([]error, 50)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got, err := r.LookupNetIP(context.Background(), "ip", "a.example")
			if err == nil && (len(got) != 1 || got[0] != addrA) {
				err = errors.New("结果不对")
			}
			results[i] = err
		}(i)
	}
	deadline := time.Now().Add(2 * time.Second)
	for up.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // 让其余 goroutine 都排到等待
	close(up.block)
	wg.Wait()
	for i, err := range results {
		if err != nil {
			t.Fatalf("第 %d 条：%v", i, err)
		}
	}
	if n := up.calls.Load(); n != 1 {
		t.Fatalf("并发 50 次应合并成 1 次上游解析，实际 %d", n)
	}
}

// 等待者自己的 ctx 结束就不等了，但不影响别人（上游那次解析照常完成并进缓存）。
func TestCachedResolverWaiterCancelDoesNotPoisonOthers(t *testing.T) {
	up := &scriptedUpstream{answers: map[string][]netip.Addr{"a.example": {addrA}}, block: make(chan struct{})}
	r, _ := newTestResolver(up)
	first := make(chan error, 1)
	go func() {
		_, err := r.LookupNetIP(context.Background(), "ip", "a.example")
		first <- err
	}()
	deadline := time.Now().Add(2 * time.Second)
	for up.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.LookupNetIP(ctx, "ip", "a.example"); !errors.Is(err, context.Canceled) {
		t.Fatalf("自己的 ctx 已取消，应立刻返回 Canceled，实际 %v", err)
	}
	close(up.block)
	if err := <-first; err != nil {
		t.Fatalf("第一个等待者不该受别人取消的影响：%v", err)
	}
}

// 上游不应答：按自己的超时失败，不等系统解析器的几十秒。
func TestCachedResolverTimesOutFast(t *testing.T) {
	up := &scriptedUpstream{block: make(chan struct{})}
	defer close(up.block)
	r, _ := newTestResolver(up)
	r.timeout = 50 * time.Millisecond
	start := time.Now()
	_, err := r.LookupNetIP(context.Background(), "ip", "slow.example")
	if err == nil {
		t.Fatal("上游不应答应失败")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("超时用了 %v", took)
	}
}

// 上游挂了：TTL 内的老结果照用，且 dnsNegativeTTL 内不再问上游；过了 dnsStaleFor 才真失败。
func TestCachedResolverServesStaleWhileUpstreamDown(t *testing.T) {
	up := &scriptedUpstream{answers: map[string][]netip.Addr{"a.example": {addrA}}}
	r, now := newTestResolver(up)
	if _, err := r.LookupNetIP(context.Background(), "ip", "a.example"); err != nil {
		t.Fatal(err)
	}
	up.mu.Lock()
	up.fail = errors.New("dns down")
	up.mu.Unlock()
	*now = now.Add(dnsPositiveTTL + time.Second)
	got, err := r.LookupNetIP(context.Background(), "ip", "a.example")
	if err != nil || len(got) != 1 || got[0] != addrA {
		t.Fatalf("上游挂了应沿用过期结果，实际 %v %v", got, err)
	}
	calls := up.calls.Load()
	if _, err := r.LookupNetIP(context.Background(), "ip", "a.example"); err != nil {
		t.Fatal(err)
	}
	if up.calls.Load() != calls {
		t.Fatal("刚失败过，dnsNegativeTTL 内不该再问上游")
	}
	*now = now.Add(dnsNegativeTTL + time.Second)
	if _, err := r.LookupNetIP(context.Background(), "ip", "a.example"); err != nil {
		t.Fatal(err)
	}
	if up.calls.Load() != calls+1 {
		t.Fatal("过了 dnsNegativeTTL 应再试一次上游")
	}
	*now = now.Add(dnsStaleFor + time.Second)
	if _, err := r.LookupNetIP(context.Background(), "ip", "a.example"); err == nil {
		t.Fatal("过期结果超过 dnsStaleFor 后不该再用")
	}
}

// 没解析过的域名、上游失败：失败结果也缓存 dnsNegativeTTL。
func TestCachedResolverNegativeCache(t *testing.T) {
	up := &scriptedUpstream{fail: errors.New("nxdomain")}
	r, now := newTestResolver(up)
	for i := 0; i < 3; i++ {
		if _, err := r.LookupNetIP(context.Background(), "ip", "nx.example"); err == nil {
			t.Fatal("应失败")
		}
	}
	if n := up.calls.Load(); n != 1 {
		t.Fatalf("负向缓存内应只打 1 次上游，实际 %d", n)
	}
	*now = now.Add(dnsNegativeTTL + time.Second)
	_, _ = r.LookupNetIP(context.Background(), "ip", "nx.example")
	if n := up.calls.Load(); n != 2 {
		t.Fatalf("负向缓存过期后应重试，实际 %d", n)
	}
}

func TestCachedResolverEmptyAnswerIsNotFound(t *testing.T) {
	up := &scriptedUpstream{}
	r, _ := newTestResolver(up)
	if _, err := r.LookupNetIP(context.Background(), "ip", "empty.example"); err == nil {
		t.Fatal("空结果应当作解析失败")
	}
}

func TestCachedResolverBounded(t *testing.T) {
	up := &scriptedUpstream{answers: map[string][]netip.Addr{}}
	r, _ := newTestResolver(up)
	for i := 0; i < dnsMaxEntries+500; i++ {
		host := "h" + strconv.Itoa(i) + ".example"
		up.mu.Lock()
		up.answers[host] = []netip.Addr{addrA}
		up.mu.Unlock()
		if _, err := r.LookupNetIP(context.Background(), "ip", host); err != nil {
			t.Fatal(err)
		}
	}
	r.mu.Lock()
	n := len(r.entries)
	r.mu.Unlock()
	if n > dnsMaxEntries {
		t.Fatalf("缓存条数 %d 超过上限 %d", n, dnsMaxEntries)
	}
}
