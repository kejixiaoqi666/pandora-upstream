package service

import (
	"testing"
	"time"
)

// 不活跃暂停读的流量：表里最早一行晚于窗口起点（被保留期清掉或还没攒够）时 covered=false，不能把缺的当 0；
// 窗口起点退到北京日零点，压缩进零点那一行的边界日流量照算。
func TestSubscriptionTrafficCoveringPG(t *testing.T) {
	e, ctx := newUsageEnv(t)
	f := newUsageFixture(t, ctx, e)
	e.mustExec(t, ctx, `DELETE FROM node_user_traffic_hourly`)
	ins := func(hour time.Time, sub any, up, down int64) {
		t.Helper()
		e.mustExec(t, ctx, `INSERT INTO node_user_traffic_hourly (hour_start, node_id, subscription_id, upload_bytes, download_bytes, billed_bytes)
			VALUES (?, ?, ?, ?, ?, 0)`, hour, f.n1, sub, up, down)
	}
	now := e.svc.now()
	from := e.hour.Add(-15*24*time.Hour + 30*time.Minute) // 不落在整点上
	d := from.In(usageLoc)
	dayStart := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, usageLoc).UTC()

	// 只有近期的数据：覆盖不到窗口起点
	ins(e.hour, f.subA, 100, 0)
	ins(e.hour, f.subB, 3, 4)
	if got, covered, err := e.svc.SubscriptionTrafficCovering(ctx, from, now); err != nil || covered || got != nil {
		t.Fatalf("数据没覆盖窗口应 covered=false、不给结果：%v %v %v", got, covered, err)
	}

	// 边界那天已压缩进北京日零点那一行（早于 from）：算进来，也让数据刚好覆盖窗口
	ins(dayStart, f.subA, 200, 300)
	got, covered, err := e.svc.SubscriptionTrafficCovering(ctx, from, now)
	if err != nil || !covered {
		t.Fatalf("应 covered=true：%v %v", covered, err)
	}
	if got[f.subA] != 600 || got[f.subB] != 7 {
		t.Fatalf("subA=%d（要 600，漏了零点行是 100），subB=%d（要 7）", got[f.subA], got[f.subB])
	}
}
