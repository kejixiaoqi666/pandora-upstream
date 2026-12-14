package core

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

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
		if _, ok := sharedDelay(l, n, debt); ok {
			return true
		}
	}
	r.CancelAt(now)
	return false
}
