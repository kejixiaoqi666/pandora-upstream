package service

// 历史数据分级压缩（compact.go）的 PostgreSQL 集成测试。

import (
	"context"
	"testing"
	"time"
)

// seedMetricPoints 从 start 起每隔 step 记一个点，共 n 个，CPU 都是 base；overrides 把第 i 个点的 CPU 换掉。
func seedMetricPoints(t *testing.T, ctx context.Context, e *trafficEnv, f trafficFixture, start time.Time, step time.Duration, n int, base int, overrides map[int]int) {
	t.Helper()
	for i := range n {
		cpu := base
		if v, ok := overrides[i]; ok {
			cpu = v
		}
		e.mustExec(t, ctx, `INSERT INTO node_metrics
			(server_id, recorded_at, cpu_bp, mem_used_bytes, mem_total_bytes, disk_used_bytes, disk_total_bytes,
			 load1_cp, load5_cp, load15_cp, net_rx_bytes, net_tx_bytes, tcp_conns, uptime_sec)
		VALUES (?, ?, ?, 500, 1000, 100, 1000, 10, 10, 10, 0, 0, 20, 0)`, f.server, start.Add(time.Duration(i)*step), cpu)
	}
}

// 指标降采样：2 天内原样；2～7 天每 5 分钟留锚点和超出容差的点；7 天以上每小时留锚点和变化最大的 6 个；重复执行不再变。
func TestCompactHistoryThinsMetricsPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)

	recent := e.hour.AddDate(0, 0, -1)
	seedMetricPoints(t, ctx, e, f, recent, 20*time.Second, 12, 1000, nil)
	// 3 天前的一个 5 分钟桶：一个尖峰（超出 10% 的容差）、一个小波动（容差内）
	fine := e.hour.AddDate(0, 0, -3)
	seedMetricPoints(t, ctx, e, f, fine, 20*time.Second, 12, 1000, map[int]int{5: 9000, 8: 1500})
	// 10 天前的一个小时桶：8 个点超出 20% 的容差，幅度各不相同
	coarse := e.hour.AddDate(0, 0, -10)
	spikes := map[int]int{}
	for i := range 8 {
		spikes[3+i*3] = 5000 + i*100
	}
	seedMetricPoints(t, ctx, e, f, coarse, 2*time.Minute, 30, 1000, spikes)
	// 12 天前的一个小时全是同一个值
	flat := e.hour.AddDate(0, 0, -12)
	seedMetricPoints(t, ctx, e, f, flat, time.Minute, 60, 1000, nil)

	in := func(start time.Time, d time.Duration) int64 {
		return e.count(t, ctx, `SELECT count(*) FROM node_metrics WHERE server_id = ? AND recorded_at >= ? AND recorded_at < ?`, f.server, start, start.Add(d))
	}
	check := func(stage string) {
		t.Helper()
		for _, c := range []struct {
			name  string
			start time.Time
			d     time.Duration
			want  int64
		}{
			{"2 天内原样", recent, 5 * time.Minute, 12},
			{"5 分钟桶留锚点和尖峰", fine, 5 * time.Minute, 2},
			{"小时桶留锚点和最大的 6 个", coarse, time.Hour, 7},
			{"一小时都一样只留 1 个", flat, time.Hour, 1},
		} {
			if got := in(c.start, c.d); got != c.want {
				t.Fatalf("%s：%s 得 %d 个点，期望 %d", stage, c.name, got, c.want)
			}
		}
	}

	res, err := e.svc.CompactHistory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.MetricsThinned != 10+23+59 {
		t.Fatalf("应删 %d 个点，得 %d", 10+23+59, res.MetricsThinned)
	}
	check("第一轮")
	if n := e.count(t, ctx, `SELECT count(*) FROM node_metrics WHERE server_id = ? AND recorded_at = ? AND cpu_bp = 9000`, f.server, fine.Add(100*time.Second)); n != 1 {
		t.Fatal("尖峰那个点应当留着")
	}
	// 小时桶里被挤掉的是幅度最小的两个
	if n := e.count(t, ctx, `SELECT count(*) FROM node_metrics WHERE server_id = ? AND recorded_at >= ? AND recorded_at < ? AND cpu_bp IN (5000, 5100)`, f.server, coarse, coarse.Add(time.Hour)); n != 0 {
		t.Fatalf("幅度最小的两个应被删，还剩 %d", n)
	}

	res, err = e.svc.CompactHistory(ctx)
	if err != nil || res.MetricsThinned != 0 {
		t.Fatalf("第二轮不该再删：%+v %v", res, err)
	}
	check("第二轮")
}

// 流量留档：3 天以后没有问题的上报清空条目原文，行与合计都在；有问题的、3 天以内的不动。
func TestCompactHistoryTrimsReportEntriesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	zeroHash := "0000000000000000000000000000000000000000000000000000000000000000"
	seed := func(rid, age string, invalid int) {
		e.mustExec(t, ctx, `INSERT INTO node_traffic_reports
			(server_id, report_id, received_at, entries, content_sha256, entry_count,
			 upload_bytes, download_bytes, invalid_count, unlisted_count)
		VALUES (?, ?, now() - interval '`+age+`', '[{"uid": 1, "upload": 7, "download": 9}]'::jsonb, decode(?, 'hex'), 1, 7, 9, ?, 0)`,
			f.server, rid, zeroHash, invalid)
	}
	seed("old-clean", "5 days", 0)
	seed("old-problem", "5 days", 1)
	seed("recent-clean", "1 day", 0)

	res, err := e.svc.CompactHistory(ctx)
	if err != nil || res.ReportsTrimmed != 1 {
		t.Fatalf("应清空 1 份：%+v %v", res, err)
	}
	for rid, want := range map[string]int64{"old-clean": 0, "old-problem": 1, "recent-clean": 1} {
		got := e.count(t, ctx, `SELECT jsonb_array_length(entries) FROM node_traffic_reports WHERE server_id = ? AND report_id = ?`, f.server, rid)
		if got != want {
			t.Fatalf("%s 的条目数得 %d，期望 %d", rid, got, want)
		}
	}
	if n := e.count(t, ctx, `SELECT upload_bytes + download_bytes + entry_count FROM node_traffic_reports WHERE server_id = ? AND report_id = 'old-clean'`, f.server); n != 17 {
		t.Fatalf("清空原文后合计与条数应不变，得 %d", n)
	}
	if res, err = e.svc.CompactHistory(ctx); err != nil || res.ReportsTrimmed != 0 {
		t.Fatalf("第二轮不该再改：%+v %v", res, err)
	}
}

// 节点 × 订阅小时汇总：按小时留期（数据保留设置，缺省 8 天）以前的按北京时间并成每天一行（落在零点），按天的合计不变；近期的小时行不动。
func TestCompactHistoryMergesOldUserHourlyPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	dayStart := func(daysAgo int) time.Time {
		cst := time.FixedZone("CST", 8*3600) // 北京时间（usage 的「一天」口径）
		d := e.hour.AddDate(0, 0, -daysAgo).In(cst)
		return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, cst).UTC()
	}
	seed := func(at time.Time, node any) {
		e.mustExec(t, ctx, `INSERT INTO node_user_traffic_hourly (hour_start, node_id, subscription_id, upload_bytes, download_bytes, billed_bytes)
			VALUES (?, ?, ?, 1, 2, 3)`, at, node, f.subA)
	}
	old := dayStart(20)
	for h := range 24 {
		seed(old.Add(time.Duration(h)*time.Hour), f.n1)
	}
	// 零点那一小时没有流量的组合：合并后新建零点行
	seed(old.Add(5*time.Hour), f.n2)
	seed(old.Add(7*time.Hour), f.n2)
	// 前一天最后一小时与后一天零点各一行：不能被并进这一天（前一天那行并到它自己那天的零点）
	seed(old.Add(-time.Hour), f.n1)
	seed(old.Add(24*time.Hour), f.n1)
	near := dayStart(5)
	for h := range 3 {
		seed(near.Add(time.Duration(h)*time.Hour), f.n1)
	}

	daily := func() int64 {
		return e.count(t, ctx, `SELECT sum(upload_bytes + 10 * download_bytes + 100 * billed_bytes)::bigint FROM node_user_traffic_hourly
			WHERE subscription_id = ? AND (hour_start AT TIME ZONE 'Asia/Shanghai')::date = (?::timestamptz AT TIME ZONE 'Asia/Shanghai')::date`, f.subA, old)
	}
	before := daily()

	res, err := e.svc.CompactHistory(ctx)
	if err != nil || res.HourlyMerged != 23+2+1 {
		t.Fatalf("应并掉 26 行：%+v %v", res, err)
	}
	if after := daily(); after != before {
		t.Fatalf("按天合计变了：%d → %d", before, after)
	}
	for _, c := range []struct {
		name string
		q    string
		args []any
		want int64
	}{
		{"n1 当天只剩零点一行", `SELECT count(*) FROM node_user_traffic_hourly WHERE node_id = ? AND hour_start >= ? AND hour_start < ?`, []any{f.n1, old, old.Add(24 * time.Hour)}, 1},
		{"n1 零点行是 24 小时之和", `SELECT upload_bytes + download_bytes + billed_bytes FROM node_user_traffic_hourly WHERE node_id = ? AND hour_start = ?`, []any{f.n1, old}, 24 * 6},
		{"n2 新建的零点行是两小时之和", `SELECT upload_bytes + download_bytes + billed_bytes FROM node_user_traffic_hourly WHERE node_id = ? AND hour_start = ?`, []any{f.n2, old}, 2 * 6},
		{"前一天最后一小时并到前一天的零点", `SELECT upload_bytes FROM node_user_traffic_hourly WHERE node_id = ? AND hour_start = ?`, []any{f.n1, old.Add(-24 * time.Hour)}, 1},
		{"前一天只剩那一行", `SELECT count(*) FROM node_user_traffic_hourly WHERE node_id = ? AND hour_start >= ? AND hour_start < ?`, []any{f.n1, old.Add(-24 * time.Hour), old}, 1},
		{"后一天零点没被并进来", `SELECT upload_bytes FROM node_user_traffic_hourly WHERE node_id = ? AND hour_start = ?`, []any{f.n1, old.Add(24 * time.Hour)}, 1},
		{"近期的小时行不动", `SELECT count(*) FROM node_user_traffic_hourly WHERE node_id = ? AND hour_start >= ? AND hour_start < ?`, []any{f.n1, near, near.Add(24 * time.Hour)}, 3},
	} {
		if got := e.count(t, ctx, c.q, c.args...); got != c.want {
			t.Fatalf("%s：得 %d，期望 %d", c.name, got, c.want)
		}
	}
	if res, err = e.svc.CompactHistory(ctx); err != nil || res.HourlyMerged != 0 {
		t.Fatalf("第二轮不该再并：%+v %v", res, err)
	}
}
