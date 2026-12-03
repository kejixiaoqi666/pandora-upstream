package redisx

import (
	"sync/atomic"
	"time"
)

// Degraded 记本进程因 Redis 不可用而降级处理的累计次数与最近一次时间（限流放行、实时推送没发出），供系统状态页显示。
// 只在内存里：Redis 断了的时候这份数正好没处可写；进程重启清零。零值可用，并发安全。
type Degraded struct {
	n    atomic.Int64
	last atomic.Int64 // UnixNano，0 = 从没发生
}

// Note 记一次降级。
func (d *Degraded) Note() {
	d.n.Add(1)
	d.last.Store(time.Now().UnixNano())
}

// Stats 返回累计次数与最近一次时间；从没发生过时为 0 与零值时间。
func (d *Degraded) Stats() (int64, time.Time) {
	last := d.last.Load()
	if last == 0 {
		return d.n.Load(), time.Time{}
	}
	return d.n.Load(), time.Unix(0, last)
}
