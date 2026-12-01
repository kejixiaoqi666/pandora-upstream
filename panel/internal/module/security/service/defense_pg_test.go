package service

// 防御上报入账（defense.go）的 PostgreSQL 集成测试。

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"
)

func defReport(e *trafficEnv, boot string, seq uint64, buckets ...DefenseBucket) DefenseReport {
	now := e.svc.now()
	return DefenseReport{
		BootID: boot, BatchSeq: seq, WindowStart: now.Add(-time.Minute), WindowEnd: now,
		Buckets: buckets, Stats: DefenseStats{Mode: "monitor", TrackedSources: 7, Tarpitted: 3},
	}
}

func defBucket(e *trafficEnv, src string, scen int, count uint32, inbound string) DefenseBucket {
	now := e.svc.now()
	return DefenseBucket{Source: netip.MustParseAddr(src), Scenario: scen, Count: count, Inbound: inbound,
		FirstAt: now.Add(-50 * time.Second), LastAt: now.Add(-10 * time.Second), Level: 2}
}

// hourlySum 读一台服务器小时汇总的事件总数。
func hourlySum(t *testing.T, e *trafficEnv, ctx context.Context, server any) int64 {
	t.Helper()
	return e.count(t, ctx, `SELECT coalesce(sum(event_count), 0) FROM node_defense_hourly WHERE server_id = ?`, server)
}

// 入账：来源按设备键规整、同键合并、无效项丢弃；小时汇总按 (来源, 场景, 入站, 子原因) 落行，状态同时写入。
func TestIngestDefenseStoresAndMergesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	r := defReport(e, "boot-1", 1,
		defBucket(e, "203.0.113.9", 6, 5, "n1"),
		defBucket(e, "203.0.113.9", 6, 2, "n1"),        // 同键合并
		defBucket(e, "::ffff:203.0.113.9", 7, 1, "n1"), // v4 映射写法归到同一来源，换场景
		defBucket(e, "2001:db8:1:2::5", 2, 4, ""),      // IPv6 规整为 /64
		defBucket(e, "2001:db8:1:2::9", 2, 6, ""),      // 同一 /64，合并
		defBucket(e, "198.51.100.1", 99, 1, "n1"),      // 场景越界，丢弃
		defBucket(e, "198.51.100.2", 6, 0, "n1"),       // 零计数，丢弃
		DefenseBucket{Scenario: 6, Count: 1},           // 无效来源，丢弃
	)
	if err := e.svc.IngestDefense(ctx, server, r); err != nil {
		t.Fatalf("IngestDefense: %v", err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_hourly WHERE server_id = ?`, server); n != 3 {
		t.Fatalf("应有 3 行（203.0.113.9×2 个场景、2001:db8:1:2::/64×1），得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT event_count FROM node_defense_hourly WHERE server_id = ? AND source = '203.0.113.9' AND scenario = 6 AND inbound = 'n1'`, server); n != 7 {
		t.Fatalf("同键应合并成 7，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT event_count FROM node_defense_hourly WHERE server_id = ? AND scenario = 2`, server); n != 10 {
		t.Fatalf("同一 /64 应合并成 10，得 %d", n)
	}
	var src string
	if err := e.row(ctx, `SELECT host(source) FROM node_defense_hourly WHERE server_id = ? AND scenario = 2`, server).Scan(&src); err != nil || src != "2001:db8:1:2::" {
		t.Fatalf("IPv6 应存 /64 前缀地址，得 %q %v", src, err)
	}
	if n := hourlySum(t, e, ctx, server); n != 18 {
		t.Fatalf("小时汇总应累计 18，得 %d", n)
	}
	var mode string
	var tracked int64
	if err := e.row(ctx, `SELECT mode, tracked_sources FROM node_defense_status WHERE server_id = ?`, server).Scan(&mode, &tracked); err != nil || mode != "monitor" || tracked != 7 {
		t.Fatalf("状态不对：%q %d %v", mode, tracked, err)
	}
}

// 内核层状态码：认识的码原样存、空串（旧节点没报）保留、不认识的存成 unknown，并能经总览读回来。
func TestIngestDefenseKernelFWCodePG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	for i, c := range []struct{ sent, want string }{
		{"ok", "ok"}, {"helper_error", "helper_error"}, {"", ""}, {"<script>x</script>", "unknown"}, {"OK", "unknown"},
	} {
		r := defReport(e, "boot-k", uint64(i+1), defBucket(e, "203.0.113.9", 6, 1, "n1"))
		r.Stats.KernelFW, r.Stats.KernelFWScanFlags = c.sent, uint64(10+i)
		if err := e.svc.IngestDefense(ctx, server, r); err != nil {
			t.Fatalf("IngestDefense: %v", err)
		}
		var code string
		var flags int64
		if err := e.row(ctx, `SELECT kernel_fw, kernel_fw_scan_flags FROM node_defense_status WHERE server_id = ?`, server).Scan(&code, &flags); err != nil || code != c.want || flags != int64(10+i) {
			t.Fatalf("发 %q 应存 %q，得 %q（flags %d）%v", c.sent, c.want, code, flags, err)
		}
	}
	ov, err := e.svc.DefenseOverview(ctx, 24)
	if err != nil || len(ov.Servers) != 1 || ov.Servers[0].KernelFW != "unknown" || ov.Servers[0].KernelFWScanFlags != 14 {
		t.Fatalf("总览应读回最后一份：%+v %v", ov.Servers, err)
	}
}

// 水位去重：同一 (服务器, boot_id) 只收批次号比水位大的。重发、乱序的旧批（含补发的中间号）都忽略，连状态也不更新；
// 换 boot_id 的进程从 1 重新计。
func TestIngestDefenseWatermarkPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	lastSeq := func(boot string) int64 {
		t.Helper()
		return e.count(t, ctx, `SELECT coalesce(max(last_seq), 0) FROM node_defense_watermarks WHERE server_id = ? AND boot_id = ?`, server, boot)
	}
	r := defReport(e, "boot-1", 1, defBucket(e, "203.0.113.9", 6, 5, "n1"))
	for i := 0; i < 3; i++ {
		if err := e.svc.IngestDefense(ctx, server, r); err != nil {
			t.Fatal(err)
		}
	}
	if n := hourlySum(t, e, ctx, server); n != 5 || lastSeq("boot-1") != 1 {
		t.Fatalf("重发三次仍应是 5、水位 1，得 %d / %d", n, lastSeq("boot-1"))
	}
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-1", 2, defBucket(e, "203.0.113.9", 6, 4, "n1"))); err != nil {
		t.Fatal(err)
	}
	if n := hourlySum(t, e, ctx, server); n != 9 || lastSeq("boot-1") != 2 {
		t.Fatalf("新批次应累加到 9、水位 2，得 %d / %d", n, lastSeq("boot-1"))
	}
	// 乱序到达的旧批：计数与状态都不能进来
	stale := defReport(e, "boot-1", 1, defBucket(e, "203.0.113.9", 6, 100, "n1"))
	stale.Stats.Mode = "enforce"
	if err := e.svc.IngestDefense(ctx, server, stale); err != nil {
		t.Fatal(err)
	}
	var mode string
	if err := e.row(ctx, `SELECT mode FROM node_defense_status WHERE server_id = ?`, server).Scan(&mode); err != nil || mode != "monitor" {
		t.Fatalf("旧批不该更新状态：%q %v", mode, err)
	}
	if n := hourlySum(t, e, ctx, server); n != 9 || lastSeq("boot-1") != 2 {
		t.Fatalf("旧批应被忽略，仍是 9 / 水位 2，得 %d / %d", n, lastSeq("boot-1"))
	}
	// 跳号（中间的被节点丢掉了）照收，水位跟到最新；之后补来的中间号不再收
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-1", 5, defBucket(e, "203.0.113.9", 6, 1, "n1"))); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-1", 3, defBucket(e, "203.0.113.9", 6, 50, "n1"))); err != nil {
		t.Fatal(err)
	}
	if n := hourlySum(t, e, ctx, server); n != 10 || lastSeq("boot-1") != 5 {
		t.Fatalf("跳号后应是 10 / 水位 5，得 %d / %d", n, lastSeq("boot-1"))
	}
	// 节点重启换了 boot_id，批次号从 1 重新开始，不能被当成旧批。
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-2", 1, defBucket(e, "203.0.113.9", 6, 1, "n1"))); err != nil {
		t.Fatal(err)
	}
	if n := hourlySum(t, e, ctx, server); n != 11 || lastSeq("boot-2") != 1 || lastSeq("boot-1") != 5 {
		t.Fatalf("新进程的第 1 批应累加到 11，两个进程各一条水位，得 %d / %d / %d", n, lastSeq("boot-2"), lastSeq("boot-1"))
	}
}

// 不合规的整份拒收：缺 boot_id / 批次号为 0 / 窗口太旧或在未来 / 桶数超限。
func TestIngestDefenseRejectsInvalidPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	now := e.svc.now()
	ok := defReport(e, "boot-1", 1, defBucket(e, "203.0.113.9", 6, 1, "n1"))
	cases := map[string]func(r *DefenseReport){
		"no boot id":   func(r *DefenseReport) { r.BootID = "" },
		"long boot id": func(r *DefenseReport) { r.BootID = string(make([]byte, 65)) },
		"zero seq":     func(r *DefenseReport) { r.BatchSeq = 0 },
		"too old":      func(r *DefenseReport) { r.WindowEnd = now.Add(-73 * time.Hour) },
		"future":       func(r *DefenseReport) { r.WindowEnd = now.Add(time.Hour) },
		"no window":    func(r *DefenseReport) { r.WindowEnd = time.Time{} },
		"too many": func(r *DefenseReport) {
			r.Buckets = make([]DefenseBucket, DefenseMaxBuckets+1)
		},
	}
	for name, mutate := range cases {
		r := ok
		mutate(&r)
		if err := e.svc.IngestDefense(ctx, server, r); !errors.Is(err, ErrDefenseReportInvalid) {
			t.Errorf("%s: 应拒收，得 %v", name, err)
		}
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_watermarks WHERE server_id = ?`, server); n != 0 {
		t.Fatalf("被拒的报告不该推进水位，得 %d", n)
	}
}

// 时间夹取：节点报的时间超出 [now-72h, now+10min] 的被夹进范围，小时汇总不会落到很久以前或未来。
func TestIngestDefenseClampsTimesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	now := e.svc.now()
	b := defBucket(e, "203.0.113.9", 6, 1, "n1")
	b.FirstAt, b.LastAt = now.Add(-400*time.Hour), now.Add(48*time.Hour)
	old := defBucket(e, "203.0.113.10", 6, 1, "n1")
	old.FirstAt, old.LastAt = now.Add(-500*time.Hour), now.Add(-400*time.Hour) // 按 last_at 落小时，太旧的夹到 now-72h
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-1", 1, b, old)); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_hourly WHERE server_id = ? AND hour_start >= ? AND hour_start <= ?`,
		server, now.Add(-73*time.Hour), now.Add(10*time.Minute)); n != 2 {
		t.Fatalf("两行小时汇总都应落在允许范围内，得 %d", n)
	}
}

// 同一小时的多批累加：最高级别取大、认证标记取或、UDP 观察只在全部批次都是观察时为真、不同凭据数取最大、
// 基础设施标记取或；入站与子原因是键的一部分，各自成行；越界的子原因记成 0，凭据数不超过连接数。
func TestIngestDefenseHourlyAggregatesPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	a := defBucket(e, "203.0.113.9", 6, 10, "n1")
	a.Level, a.ObserveOnly, a.DistinctCredentials, a.Infrastructure = 1, true, 8, true
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-1", 1, a)); err != nil {
		t.Fatal(err)
	}
	b := defBucket(e, "203.0.113.9", 6, 3, "n1")
	b.Level, b.Authenticated, b.DistinctCredentials = 3, true, 2
	c := defBucket(e, "203.0.113.9", 6, 4, "n1")
	c.Detail, c.DistinctCredentials = 3, 9 // 凭据数超过连接数，按连接数截
	d0 := defBucket(e, "203.0.113.9", 6, 5, "n2")
	d0.Infrastructure, d0.DistinctCredentials = true, 3 // 同一批里先到的桶带标记，后到的不带：合并后标记要留住、凭据数取大
	d := defBucket(e, "203.0.113.9", 6, 1, "n2")
	x := defBucket(e, "203.0.113.9", 6, 1, "n1")
	x.Detail = 99 // 越界子原因 → 0，与 b 合并
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-1", 2, b, c, d0, d, x)); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_defense_hourly WHERE server_id = ?`, server); n != 3 {
		t.Fatalf("应有 3 行（n1/0、n1/3、n2/0），得 %d", n)
	}
	var count, level, creds int64
	var auth, observe, infra bool
	if err := e.row(ctx, `SELECT event_count, max_level, authenticated, observe_only, distinct_credentials, infrastructure
		FROM node_defense_hourly WHERE server_id = ? AND inbound = 'n1' AND detail = 0`, server).Scan(&count, &level, &auth, &observe, &creds, &infra); err != nil {
		t.Fatal(err)
	}
	if count != 14 || level != 3 || !auth || observe || creds != 8 || !infra {
		t.Fatalf("小时汇总不对：count=%d level=%d auth=%v observe=%v creds=%d infra=%v", count, level, auth, observe, creds, infra)
	}
	if err := e.row(ctx, `SELECT event_count, distinct_credentials, infrastructure FROM node_defense_hourly WHERE server_id = ? AND inbound = 'n1' AND detail = 3`, server).Scan(&count, &creds, &infra); err != nil {
		t.Fatal(err)
	}
	if count != 4 || creds != 4 || infra {
		t.Fatalf("子原因 3 那行不对：count=%d creds=%d infra=%v", count, creds, infra)
	}
	if err := e.row(ctx, `SELECT event_count, distinct_credentials, infrastructure FROM node_defense_hourly WHERE server_id = ? AND inbound = 'n2'`, server).Scan(&count, &creds, &infra); err != nil {
		t.Fatal(err)
	}
	if count != 6 || creds != 3 || !infra {
		t.Fatalf("入站 n2 应单独成行、同批合并取大取或：count=%d creds=%d infra=%v", count, creds, infra)
	}
}

// 保留期：水位 3 天没动就清，小时汇总留一年，分别按各自的截止时间清。
func TestPurgeDefenseRetentionPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	now := e.svc.now()
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-1", 1, defBucket(e, "203.0.113.9", 6, 5, "n1"))); err != nil {
		t.Fatal(err)
	}
	// 把水位改成 4 天没动、小时汇总改成 366 天前。
	e.mustExec(t, ctx, `UPDATE node_defense_watermarks SET updated_at = ? WHERE server_id = ?`, now.AddDate(0, 0, -4), server)
	e.mustExec(t, ctx, `UPDATE node_defense_hourly SET hour_start = ? WHERE server_id = ?`, now.AddDate(0, 0, -366).Truncate(time.Hour), server)

	purge := func(table string) int64 {
		t.Helper()
		n, err := e.svc.PurgeDefenseRetention(ctx, table, now, 100)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		return n
	}
	if purge("node_defense_watermarks") != 1 || purge("node_defense_hourly") != 1 {
		t.Fatal("过期的水位、小时汇总各应清掉 1 行")
	}
	if n := e.count(t, ctx, `SELECT (SELECT count(*) FROM node_defense_watermarks) + (SELECT count(*) FROM node_defense_hourly)`); n != 0 {
		t.Fatalf("应清空，得 %d", n)
	}
	// 规则历史不清理：不是保留期表。
	if _, err := e.svc.PurgeDefenseRetention(ctx, "node_defense_rules", now, 100); err == nil {
		t.Fatal("规则表不该在保留期清理里")
	}

	// 没过期的不动：2 天前的水位、20 天前的小时汇总（小时统计缺省留 30 天，数据保留设置）。
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-1", 2, defBucket(e, "203.0.113.9", 6, 5, "n1"))); err != nil {
		t.Fatal(err)
	}
	e.mustExec(t, ctx, `UPDATE node_defense_watermarks SET updated_at = ? WHERE server_id = ?`, now.AddDate(0, 0, -2), server)
	e.mustExec(t, ctx, `UPDATE node_defense_hourly SET hour_start = ? WHERE server_id = ?`, now.AddDate(0, 0, -20).Truncate(time.Hour), server)
	if purge("node_defense_watermarks") != 0 || purge("node_defense_hourly") != 0 {
		t.Fatal("没过期的不该被清")
	}
}

// 风控保留期（worker 的 retention:security，B1 起从 serve 的循环挪来）：缺省 30 天，31 天前的事件删掉、29 天前的留着。
func TestPurgeRetentionGuardEventsPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	now := e.svc.now()
	for _, days := range []int{31, 29} {
		e.mustExec(t, ctx, `INSERT INTO guard_events (at, scope, verdict, reason, ip) VALUES (?, 'site', 'blocked', 'rate', '203.0.113.7')`,
			now.AddDate(0, 0, -days))
	}
	if err := e.svc.PurgeRetention(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM guard_events WHERE ip = '203.0.113.7'`); n != 1 {
		t.Fatalf("应只剩 29 天前的一条，得 %d", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM guard_events WHERE ip = '203.0.113.7' AND at < ?`, now.AddDate(0, 0, -30)); n != 0 {
		t.Fatal("31 天前的事件没删")
	}
}

// 防御统计只保留最新的一份；同一进程的丢桶数累加，换进程重新计。
func TestUpsertDefenseStatusKeepsNewestPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	r1 := defReport(e, "boot-1", 1, defBucket(e, "203.0.113.9", 6, 1, "n1"))
	r1.DroppedBuckets = 4
	r2 := defReport(e, "boot-1", 2, defBucket(e, "203.0.113.9", 6, 1, "n1"))
	r2.DroppedBuckets = 6
	r2.Stats.Mode = "enforce"
	if err := e.svc.IngestDefense(ctx, server, r1); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.IngestDefense(ctx, server, r2); err != nil {
		t.Fatal(err)
	}
	var dropped int64
	var mode string
	if err := e.row(ctx, `SELECT dropped_buckets, mode FROM node_defense_status WHERE server_id = ?`, server).Scan(&dropped, &mode); err != nil || dropped != 10 || mode != "enforce" {
		t.Fatalf("同一进程丢桶数应累加：%d %q %v", dropped, mode, err)
	}
	r3 := defReport(e, "boot-2", 1, defBucket(e, "203.0.113.9", 6, 1, "n1"))
	r3.DroppedBuckets = 1
	if err := e.svc.IngestDefense(ctx, server, r3); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `SELECT dropped_buckets FROM node_defense_status WHERE server_id = ?`, server).Scan(&dropped); err != nil || dropped != 1 {
		t.Fatalf("换进程应重新计：%d %v", dropped, err)
	}
}

// 两台实例同一服务器（各自的 boot_id）交替上报时，时间更早的那份不能把统计覆盖回去（水位按进程分，挡不住这种情况，靠 reported_at）。
func TestUpsertDefenseStatusOlderReportDoesNotOverwritePG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	base := e.svc.now()

	e.svc.now = func() time.Time { return base.Add(2 * time.Minute) }
	newer := defReport(e, "boot-a", 1, defBucket(e, "203.0.113.9", 6, 1, "n1"))
	newer.Stats.Mode = "enforce"
	newer.Stats.Tarpitted = 50
	if err := e.svc.IngestDefense(ctx, server, newer); err != nil {
		t.Fatal(err)
	}

	e.svc.now = func() time.Time { return base }
	older := defReport(e, "boot-b", 1, defBucket(e, "203.0.113.9", 6, 1, "n1"))
	older.Stats.Mode = "monitor"
	older.Stats.Tarpitted = 5
	if err := e.svc.IngestDefense(ctx, server, older); err != nil {
		t.Fatal(err)
	}

	var mode string
	var tarpitted int64
	if err := e.row(ctx, `SELECT mode, tarpitted FROM node_defense_status WHERE server_id = ?`, server).Scan(&mode, &tarpitted); err != nil {
		t.Fatal(err)
	}
	if mode != "enforce" || tarpitted != 50 {
		t.Fatalf("较旧的报告覆盖了较新的统计：mode=%q tarpitted=%d", mode, tarpitted)
	}
	// 但较旧的那份事件照常入账（另一个进程的第 1 批，不是旧批）。
	if n := hourlySum(t, e, ctx, server); n != 2 {
		t.Fatalf("两份都应入账，得 %d", n)
	}
}

// 按天汇总：从小时汇总重算昨天与今天（UTC），来源角色按「这一天、这台服务器」定（基础设施 > 认证过 > 陌生），
// 更早的天不动；重复执行不改写，新数据进来再跑会更新当天的行。
func TestRollupDefenseDailyPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	server := seedTrafficServer(t, ctx, e)
	now := time.Date(2026, 11, 9, 5, 0, 0, 0, time.UTC)
	e.svc.now = func() time.Time { return now }
	at := func(b DefenseBucket, ts time.Time) DefenseBucket {
		b.FirstAt, b.LastAt = ts, ts
		return b
	}
	today := func(h int) time.Time { return time.Date(2026, 11, 9, h, 0, 0, 0, time.UTC) }
	old := at(defBucket(e, "203.0.113.9", 6, 7, "n1"), time.Date(2026, 11, 7, 10, 0, 0, 0, time.UTC))
	y := at(defBucket(e, "203.0.113.1", 6, 4, "n1"), time.Date(2026, 11, 8, 1, 0, 0, 0, time.UTC)) // 昨天、早于 now 的钟点
	s1 := at(defBucket(e, "203.0.113.1", 6, 2, "n2"), today(1))
	a1 := at(defBucket(e, "203.0.113.2", 6, 3, "n1"), today(2))
	a1.Authenticated = true
	a2 := at(defBucket(e, "203.0.113.2", 7, 5, "n1"), today(3)) // 同一天认证过的来源，其余事件也算认证过
	inf := at(defBucket(e, "198.51.100.7", 6, 10, "n1"), today(4))
	inf.Authenticated, inf.Infrastructure = true, true
	s2 := at(defBucket(e, "203.0.113.3", 6, 1, "n1"), today(4))
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-1", 1, old, y, s1, a1, a2, inf, s2)); err != nil {
		t.Fatal(err)
	}
	n, err := e.svc.RollupDefenseDaily(ctx)
	if err != nil || n != 4 {
		t.Fatalf("应写 4 行（昨天陌生、今天三类），得 %d err=%v", n, err)
	}
	cell := func(day, role, col string) int64 {
		return e.count(t, ctx, `SELECT coalesce(sum(`+col+`), -1) FROM node_defense_daily WHERE server_id = ? AND day = ?::date AND role = ?`, server, day, role)
	}
	want := []struct {
		day, role       string
		events, sources int64
	}{
		{"2026-11-08", "stranger", 4, 1},
		{"2026-11-09", "stranger", 3, 2},
		{"2026-11-09", "authenticated", 8, 1},
		{"2026-11-09", "infrastructure", 10, 1},
	}
	for _, w := range want {
		if ev, src := cell(w.day, w.role, "event_count"), cell(w.day, w.role, "source_count"); ev != w.events || src != w.sources {
			t.Fatalf("%s %s：事件 %d 来源 %d，期望 %d / %d", w.day, w.role, ev, src, w.events, w.sources)
		}
	}
	if c := e.count(t, ctx, `SELECT count(*) FROM node_defense_daily WHERE server_id = ? AND day < '2026-11-08'`, server); c != 0 {
		t.Fatalf("前天的不在重算范围内，得 %d 行", c)
	}
	if n, err := e.svc.RollupDefenseDaily(ctx); err != nil || n != 0 {
		t.Fatalf("没有新数据时重跑不改写，得 %d err=%v", n, err)
	}
	more := at(defBucket(e, "203.0.113.4", 6, 6, "n1"), today(4))
	if err := e.svc.IngestDefense(ctx, server, defReport(e, "boot-1", 2, more)); err != nil {
		t.Fatal(err)
	}
	if n, err := e.svc.RollupDefenseDaily(ctx); err != nil || n != 1 {
		t.Fatalf("新数据进来只更新今天的陌生行，得 %d err=%v", n, err)
	}
	if ev, src := cell("2026-11-09", "stranger", "event_count"), cell("2026-11-09", "stranger", "source_count"); ev != 9 || src != 3 {
		t.Fatalf("今天陌生应为 9 / 3，得 %d / %d", ev, src)
	}
}
