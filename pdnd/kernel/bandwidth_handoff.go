package kernel

import (
	"slices"
	"sync/atomic"
	"time"
	"unsafe"
)

// 只让本地队首参与跨代竞争。余额用还清欠款的时间表示，两个进程只能各自扣一次。
func (b *nodeBandwidth) sharedWait(n int, debt float64) time.Duration {
	if b.shared == nil {
		return 0
	}
	for {
		now := time.Now().UnixNano()
		last := b.shared.Load()
		if wait := last - now - int64(debt*1e9/b.rate); wait > 0 {
			return time.Duration(wait)
		}
		cost := (int64(n)*1e9 + int64(b.rate) - 1) / int64(b.rate)
		if b.shared.CompareAndSwap(last, max(last, now-int64(b.burst*1e9/b.rate))+cost) {
			return 0
		}
	}
}

// 主循环已暂停，按完整入站标签排序，让两代用同一行。
func (c *NativeCore) BandwidthBuckets() []*nodeBandwidth {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var tags []string
	for tag, in := range c.inbounds {
		if in.plane.bw != nil {
			tags = append(tags, tag)
		}
	}
	slices.Sort(tags)
	buckets := make([]*nodeBandwidth, 0, len(tags))
	for _, tag := range tags {
		buckets = append(buckets, c.inbounds[tag].plane.bw)
	}
	return buckets
}

func BindBandwidth(buckets []*nodeBandwidth, data []byte, owner bool) func() {
	for i, b := range buckets {
		b.mu.Lock()
		slot := (*atomic.Int64)(unsafe.Pointer(&data[8*i]))
		if owner {
			now := time.Now()
			b.refillLocked(now)
			slot.Store(now.UnixNano() - int64(b.tokens*1e9/b.rate))
		}
		b.shared = slot
		b.mu.Unlock()
	}
	return func() {
		for _, b := range buckets {
			b.mu.Lock()
			now := time.Now()
			b.refillLocked(now)
			b.tokens = min(b.tokens, float64(now.UnixNano()-b.shared.Load())*b.rate/1e9)
			b.shared = nil
			b.mu.Unlock()
		}
	}
}
