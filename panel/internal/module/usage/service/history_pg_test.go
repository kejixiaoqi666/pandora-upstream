package service

import (
	"testing"
	"time"
)

// 订阅流量历史：两个序列连续补零；只算这份订阅、窗口内的行；按日按北京时间切天；Billed 是扣量口径。
func TestSubscriptionTrafficPG(t *testing.T) {
	e, ctx := newUsageEnv(t)
	f := newUsageFixture(t, ctx, e)
	now := e.svc.now()
	ins := func(hour time.Time, node, sub any, up, down, billed int64) {
		t.Helper()
		e.mustExec(t, ctx, `INSERT INTO node_user_traffic_hourly (hour_start, node_id, subscription_id, upload_bytes, download_bytes, billed_bytes)
			VALUES (?, ?, ?, ?, ?, ?)`, hour, node, sub, up, down, billed)
	}
	// 当前小时：两个节点合计；上一小时一个节点
	ins(e.hour, f.n1, f.subA, 100, 200, 300)
	ins(e.hour, f.n2, f.subA, 1, 2, 5)
	ins(e.hour.Add(-time.Hour), f.n1, f.subA, 10, 20, 30)
	// 别的订阅、72 小时窗口之外（但仍在 31 天内）、31 天之外
	ins(e.hour, f.n1, f.subB, 999, 999, 999)
	old := e.hour.Add(-100 * time.Hour)
	ins(old, f.n1, f.subA, 7, 8, 9)
	ins(e.hour.Add(-40*24*time.Hour), f.n1, f.subA, 1, 1, 1)

	got, err := e.svc.SubscriptionTraffic(ctx, f.subA)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Hourly) != TrafficHistoryHours || len(got.Daily) != TrafficHistoryDays {
		t.Fatalf("序列长度：小时 %d、日 %d", len(got.Hourly), len(got.Daily))
	}
	last := got.Hourly[len(got.Hourly)-1]
	if !last.At.Equal(e.hour) || last.Upload != 101 || last.Download != 202 || last.Billed != 305 {
		t.Fatalf("当前小时应合并两个节点：%+v", last)
	}
	if prev := got.Hourly[len(got.Hourly)-2]; prev.Upload != 10 || prev.Download != 20 || prev.Billed != 30 {
		t.Fatalf("上一小时：%+v", prev)
	}
	var hourSum int64
	for i, p := range got.Hourly {
		hourSum += p.Billed
		if i > 0 && !p.At.Equal(got.Hourly[i-1].At.Add(time.Hour)) {
			t.Fatalf("小时序列不连续：%v → %v", got.Hourly[i-1].At, p.At)
		}
	}
	if hourSum != 335 {
		t.Fatalf("72 小时窗口外与别的订阅不该计入：合计 %d", hourSum)
	}

	// 按日：窗口内的 4 行（含 100 小时前那行）都在，31 天之外的不在；每天按北京时间切
	var dayBilled int64
	for i, p := range got.Daily {
		dayBilled += p.Billed
		if i > 0 && !p.At.Equal(got.Daily[i-1].At.AddDate(0, 0, 1)) {
			t.Fatalf("日序列不连续：%v → %v", got.Daily[i-1].At, p.At)
		}
	}
	if dayBilled != 344 {
		t.Fatalf("按日合计应为 335+9，得 %d", dayBilled)
	}
	want := now.In(usageLoc).Format(time.DateOnly)
	if today := got.Daily[len(got.Daily)-1].At.Format(time.DateOnly); today != want {
		t.Fatalf("最后一天应是北京时间的今天 %s，得 %s", want, today)
	}

	empty, err := e.svc.SubscriptionTraffic(ctx, f.subA)
	if err != nil || len(empty.Daily) != TrafficHistoryDays {
		t.Fatalf("重复读：%v", err)
	}
}

// 北京时间切天：UTC 16:00 是北京时间次日 0 点，应记到次日。
func TestSubscriptionTrafficDayBoundaryPG(t *testing.T) {
	e, ctx := newUsageEnv(t)
	f := newUsageFixture(t, ctx, e)
	// 取最近的一个 UTC 16:00 整点（不晚于当前小时）
	h := e.hour
	for h.UTC().Hour() != 16 {
		h = h.Add(-time.Hour)
	}
	e.mustExec(t, ctx, `INSERT INTO node_user_traffic_hourly (hour_start, node_id, subscription_id, upload_bytes, download_bytes, billed_bytes)
		VALUES (?, ?, ?, 0, 5, 5), (?, ?, ?, 0, 7, 7)`,
		h, f.n1, f.subA, h.Add(-time.Hour), f.n1, f.subA)
	got, err := e.svc.SubscriptionTraffic(ctx, f.subA)
	if err != nil {
		t.Fatal(err)
	}
	cst := h.In(usageLoc).Format(time.DateOnly)
	prevCST := h.Add(-time.Hour).In(usageLoc).Format(time.DateOnly)
	if cst == prevCST {
		t.Fatalf("测试前提：16:00 UTC 与 15:00 UTC 应落在北京时间的不同天")
	}
	byDay := map[string]int64{}
	for _, p := range got.Daily {
		byDay[p.At.Format(time.DateOnly)] = p.Billed
	}
	if byDay[cst] != 5 || byDay[prevCST] != 7 {
		t.Fatalf("北京时间切天：%s=%d（要 5）、%s=%d（要 7）", cst, byDay[cst], prevCST, byDay[prevCST])
	}
}
