package core

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"weak"

	"golang.org/x/time/rate"
)

// 适配器和在途连接只持有 *rate.Limiter。用弱键让总桶跟随节点桶的生命周期，
// 既不因删除用户提前解绑在途连接，也不让全局索引留住已关闭的连接。
var totals sync.Map

func linkTotal(l, total *rate.Limiter) {
	key := weak.Make(l)
	if total == nil {
		totals.Delete(key)
	} else if _, loaded := totals.Swap(key, total); !loaded {
		runtime.AddCleanup(l, func(k weak.Pointer[rate.Limiter]) { totals.Delete(k) }, key)
	}
}

// 交接期间两代共用一个发完已预约字节的时刻。每次只做一次原子预约，
// 等待不持锁；解绑必须等所有访问映射的读者退出，不能等睡眠中的连接。
var speedGates = struct {
	sync.RWMutex
	slots map[*rate.Limiter]*atomic.Int64
}{slots: make(map[*rate.Limiter]*atomic.Int64)}

func BindSpeed(l *rate.Limiter, slot *atomic.Int64, owner bool) func() {
	speedGates.Lock()
	defer speedGates.Unlock()
	if owner {
		now := time.Now()
		slot.Store(now.UnixNano() - int64(l.TokensAt(now)*1e9/float64(l.Limit())))
	}
	speedGates.slots[l] = slot
	return func() { speedGates.Lock(); delete(speedGates.slots, l); speedGates.Unlock() }
}

func sharedDelay(l *rate.Limiter, n int, maxDelay time.Duration) (time.Duration, bool) {
	speedGates.RLock()
	defer speedGates.RUnlock()
	slot := speedGates.slots[l]
	if slot == nil {
		return 0, true
	}
	bps := int64(l.Limit())
	cost := (int64(n)*1e9 + bps - 1) / bps
	burst := int64(l.Burst()) * 1e9 / bps
	for {
		now := time.Now().UnixNano()
		last := slot.Load()
		next := max(last, now-burst) + cost
		delay := time.Duration(max(next-now, 0))
		if delay > maxDelay {
			return 0, false
		}
		if slot.CompareAndSwap(last, next) {
			return delay, true
		}
	}
}

func WaitSpeed(ctx context.Context, l *rate.Limiter, n int) error {
	if err := waitOne(ctx, l, n); err != nil {
		return err
	}
	if total, ok := totals.Load(weak.Make(l)); ok {
		return waitOne(ctx, total.(*rate.Limiter), n)
	}
	return nil
}

func waitOne(ctx context.Context, l *rate.Limiter, n int) error {
	if err := l.WaitN(ctx, n); err != nil {
		return err
	}
	delay, _ := sharedDelay(l, n, 1<<63-1)
	if delay == 0 {
		return nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func AllowSpeed(l *rate.Limiter, n int, debt time.Duration) bool {
	now := time.Now()
	r := l.ReserveN(now, n)
	if !r.OK() {
		return false
	}
	if r.DelayFrom(now) <= debt {
		total, linked := totals.Load(weak.Make(l))
		if _, ok := sharedDelay(l, n, debt); ok && (!linked || AllowSpeed(total.(*rate.Limiter), n, debt)) {
			return true
		}
	}
	r.CancelAt(now)
	return false
}
