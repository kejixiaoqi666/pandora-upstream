package outbound

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"runtime"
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

// 发起解析的调用方同样只按自己的 ctx 等：上游不应答时随 ctx 返回，解析在后台照常完成并进缓存（改前发起者
// 同步解析，要等满 r.timeout）。分流的 IP 类规则按需解析靠它让拨号的 ctx 管得住等待。
func TestCachedResolverInitiatorHonorsContext(t *testing.T) {
	up := &scriptedUpstream{answers: map[string][]netip.Addr{"slow.example": {addrA}}, block: make(chan struct{})}
	r, _ := newTestResolver(up)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := r.LookupNetIP(ctx, "ip", "slow.example"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("应随 ctx 超时，得到 %v", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("发起者等了 %v，ctx 只给了 50ms", took)
	}
	close(up.block)
	got, err := r.LookupNetIP(context.Background(), "ip", "slow.example")
	if err != nil || len(got) != 1 || got[0] != addrA {
		t.Fatalf("后台解析应完成：%v %v", got, err)
	}
	if n := up.calls.Load(); n != 1 {
		t.Fatalf("应只解析一次，实际 %d", n)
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

// Peek 只查缓存、不等：没命中时在后台发起一次解析（并发的 Peek 与 LookupNetIP 合并成一次），解析完的结果与
// 失败（负向缓存）之后都能 Peek 到。没命中不发起解析的话，只查缓存的调用方（SS 的 UDP 读循环）永远拿不到结果。
func TestCachedResolverPeek(t *testing.T) {
	up := &scriptedUpstream{answers: map[string][]netip.Addr{"a.example": {addrA}}, block: make(chan struct{})}
	r, _ := newTestResolver(up)
	for range 20 {
		if got, ok := r.Peek("ip", "a.example", 1); ok || got != nil {
			t.Fatalf("解析还没完成，Peek 得到 %v %v", got, ok)
		}
	}
	waited := make(chan []netip.Addr, 1)
	go func() {
		got, _ := r.LookupNetIP(context.Background(), "ip", "a.example")
		waited <- got
	}()
	close(up.block)
	if got := <-waited; len(got) != 1 || got[0] != addrA {
		t.Fatalf("与 Peek 发起的解析合并的 LookupNetIP 得到 %v", got)
	}
	if got, ok := r.Peek("ip", "a.example", 1); !ok || len(got) != 1 || got[0] != addrA {
		t.Fatalf("解析完 Peek 得到 %v %v", got, ok)
	}
	if n := up.calls.Load(); n != 1 {
		t.Fatalf("20 次 Peek 加 1 次 LookupNetIP 应合并成 1 次上游解析，实际 %d", n)
	}

	up.mu.Lock()
	up.fail = errors.New("nxdomain")
	up.mu.Unlock()
	if _, ok := r.Peek("ip", "nx.example", 1); ok {
		t.Fatal("没解析过的名字 Peek 应没命中")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		got, ok := r.Peek("ip", "nx.example", 1)
		if ok {
			if got != nil {
				t.Fatalf("解析失败后 Peek 得到 %v，期望空", got)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("后台解析 2 秒内没有记进缓存")
		}
		time.Sleep(time.Millisecond)
	}
}

// Peek 后台解析有全局在途上限：上游 DNS 卡住时，一串不同的名字（一个用户发往随机子域名就是这样）只起
// dnsMaxPeekInflight 个解析，不再每个名字一个 goroutine；满了的 Peek 照样返回没命中（调用方按「还不知道」
// 丢包）。解析结束、名额归还后，新的名字照常发起。改前 10000 个名字留下 10000 个在途解析与 goroutine。
// 这里用 16 个发起者，单个发起者的份额见 TestCachedResolverPeekPerOwnerShare。
func TestCachedResolverPeekBoundsInflight(t *testing.T) {
	up := &scriptedUpstream{block: make(chan struct{})}
	r, _ := newTestResolver(up)
	before := runtime.NumGoroutine()
	for i := range 10000 {
		if _, ok := r.Peek("ip", fmt.Sprintf("n%d.example", i), int64(i%16)); ok { // 16 个发起者，各自份额之和超过全局上限
			t.Fatalf("第 %d 个名字 Peek 命中了", i)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for up.calls.Load() < dnsMaxPeekInflight && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if n := up.calls.Load(); n != dnsMaxPeekInflight {
		t.Fatalf("上游被问了 %d 次，期望正好 %d 次（在途上限）", n, dnsMaxPeekInflight)
	}
	if d := runtime.NumGoroutine() - before; d > dnsMaxPeekInflight+16 {
		t.Fatalf("多了 %d 个 goroutine，上限 %d", d, dnsMaxPeekInflight)
	}
	r.mu.Lock()
	inflight := len(r.inflight)
	r.mu.Unlock()
	if inflight != dnsMaxPeekInflight {
		t.Fatalf("在途 %d 个，期望 %d", inflight, dnsMaxPeekInflight)
	}

	close(up.block)
	deadline = time.Now().Add(2 * time.Second)
	for {
		r.mu.Lock()
		peeking := r.peeking
		r.mu.Unlock()
		if peeking == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("解析结束后还占着 %d 个名额", peeking)
		}
		time.Sleep(time.Millisecond)
	}
	calls := up.calls.Load()
	if _, ok := r.Peek("ip", "after.example", 1); ok {
		t.Fatal("新名字不该命中")
	}
	deadline = time.Now().Add(2 * time.Second)
	for up.calls.Load() == calls {
		if time.Now().After(deadline) {
			t.Fatal("名额归还后新名字没有发起解析")
		}
		time.Sleep(time.Millisecond)
	}
}

// Peek 的名额按发起者分份额（全局的 1/dnsPeekPerOwnerDiv）：上游卡住时发起者 1 发 400 个不同名字只占得到自己那一份，
// 发起者 2 发往新名字照常发起解析；1 的份额满了只有 1 发不起新的。改前一个发起者就能占满全局 256 个，别人一次都发不起。
func TestCachedResolverPeekPerOwnerShare(t *testing.T) {
	up := &scriptedUpstream{block: make(chan struct{})}
	r, _ := newTestResolver(up)
	share := int64(dnsMaxPeekInflight / dnsPeekPerOwnerDiv)
	waitCalls := func(want int64) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for up.calls.Load() < want && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		if n := up.calls.Load(); n != want {
			t.Fatalf("上游被问了 %d 次，期望 %d 次", n, want)
		}
	}
	for i := range 400 {
		r.Peek("ip", fmt.Sprintf("a%d.example", i), 1)
	}
	waitCalls(share)
	for i := range 10 {
		r.Peek("ip", fmt.Sprintf("b%d.example", i), 2)
	}
	waitCalls(share + 10)
	r.Peek("ip", "a-more.example", 1)
	waitCalls(share + 10)

	close(up.block)
	deadline := time.Now().Add(2 * time.Second)
	for {
		r.mu.Lock()
		left := len(r.peekingBy)
		r.mu.Unlock()
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("解析结束后还有 %d 个发起者占着份额", left)
		}
		time.Sleep(time.Millisecond)
	}
}
