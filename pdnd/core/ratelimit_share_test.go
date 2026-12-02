package core

import (
	"sync"
	"testing"
)

// 共用后两个适配器拿到同一个令牌桶：同一用户同时连两个入站，限速不翻倍。
func TestSpeedLimitersShareOneBucket(t *testing.T) {
	var hub, a, b SpeedLimiters
	a.Share(&hub, 0)
	b.Share(&hub, 0)
	u := User{ID: 7, SpeedLimit: 1000}
	la, lb := a.For(u), b.For(u)
	if la == nil || la != lb {
		t.Fatalf("两个入站应共用同一个桶：%p %p", la, lb)
	}
	// 改限速：任一入站取到的都是重建后的同一个新桶。
	u.SpeedLimit = 2000
	na, nb := a.For(u), b.For(u)
	if na == la || na != nb {
		t.Fatalf("改限速后应共用新桶：old=%p a=%p b=%p", la, na, nb)
	}
	// 改成不限：任一入站取到 nil，旧桶被清。
	u.SpeedLimit = 0
	if a.For(u) != nil || b.For(u) != nil {
		t.Fatal("不限速应返回 nil")
	}
	u.SpeedLimit = 2000
	if a.For(u) == na {
		t.Fatal("不限速后再限速应是新桶")
	}
}

// 没共用时各入站各一个桶（旧行为），不同用户互不影响，Share 自己或 nil 不生效。
func TestSpeedLimitersDefaultIndependent(t *testing.T) {
	var a, b SpeedLimiters
	a.Share(nil, 0)
	a.Share(&a, 0)
	u := User{ID: 1, SpeedLimit: 500}
	if a.For(u) == b.For(u) {
		t.Fatal("未共用时两个入站应各有一个桶")
	}
	if a.For(User{ID: 2, SpeedLimit: 500}) == a.For(u) {
		t.Fatal("不同用户不能共用桶")
	}
}

// 并发取桶：-race 下不出数据竞争，且始终是同一个桶。
func TestSpeedLimitersSharedConcurrent(t *testing.T) {
	var hub SpeedLimiters
	var ls [4]SpeedLimiters
	for i := range ls {
		ls[i].Share(&hub, 0)
	}
	u := User{ID: 3, SpeedLimit: 800}
	want := ls[0].For(u)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if ls[i%4].For(u) != want {
					t.Error("桶不一致")
					return
				}
				ls[i%4].For(User{ID: 99, SpeedLimit: 0})
			}
		}(i)
	}
	wg.Wait()
}

// 节点级限速最高：用户生效速度 = min(用户值, 节点上限)，用户不限速时取节点上限；节点没设上限不影响。
func TestSpeedLimitersNodeCap(t *testing.T) {
	var s SpeedLimiters
	s.Share(nil, 1000)
	cases := []struct {
		user    int
		wantBps int // 0 = 不限（nil）
	}{
		{0, SpeedLimitBytesPerSecond(1000)},    // 用户不限，取节点上限
		{5000, SpeedLimitBytesPerSecond(1000)}, // 用户比节点快，压到节点上限
		{400, SpeedLimitBytesPerSecond(400)},   // 用户更慢，按用户的
	}
	for _, c := range cases {
		l := s.For(User{ID: 1, SpeedLimit: c.user})
		if l == nil || int(l.Limit()) != c.wantBps {
			t.Fatalf("用户 %d kbps：期望 %d B/s，得到 %v", c.user, c.wantBps, l)
		}
	}
	var none SpeedLimiters
	if none.For(User{ID: 1, SpeedLimit: 0}) != nil {
		t.Fatal("节点没设上限、用户不限速应不限")
	}
	if l := none.For(User{ID: 1, SpeedLimit: 800}); l == nil || int(l.Limit()) != SpeedLimitBytesPerSecond(800) {
		t.Fatal("节点没设上限应按用户值")
	}
}

// 共用桶下，节点上限相同的入站共用一个桶，不同的各算各的；同一用户的桶数有上限。
func TestSpeedLimitersSharedNodeCaps(t *testing.T) {
	var hub, a, b, c SpeedLimiters
	a.Share(&hub, 1000)
	b.Share(&hub, 1000)
	c.Share(&hub, 500)
	u := User{ID: 9, SpeedLimit: 0}
	if a.For(u) == nil || a.For(u) != b.For(u) {
		t.Fatal("同节点上限的两个入站应共用一个桶")
	}
	if a.For(u) == c.For(u) {
		t.Fatal("节点上限不同的入站不能共用桶")
	}
	for kbps := 1; kbps <= 20; kbps++ {
		hub.forEffective(User{ID: 9, SpeedLimit: kbps})
	}
	hub.mu.RLock()
	n := len(hub.m[9])
	hub.mu.RUnlock()
	if n > maxLimiterEntriesPerUser {
		t.Fatalf("同一用户桶数 %d 超过上限 %d", n, maxLimiterEntriesPerUser)
	}
}
