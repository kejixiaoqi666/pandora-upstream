package service

// 保留期清理（retention.go）的 PostgreSQL 集成测试。

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 入账时比窗口登记保留期（7 天）更旧的窗口直接丢掉，所以老数据用 SQL 造。
func seedRetention(t *testing.T, e *env, ctx context.Context, server uuid.UUID, end time.Time, dst string) {
	t.Helper()
	start := end.Add(-5 * time.Minute)
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO access_windows (server_id, window_start, window_end, buckets) VALUES (?, ?, ?, 1)`, []any{server, start, end}},
		{`INSERT INTO access_origins (server_id, inbound) VALUES (?, 'in-1') ON CONFLICT DO NOTHING`, []any{server}},
		{`INSERT INTO access_daily (origin_id, node_uid, day, src, dst, port, udp, conns, first_at, last_at)
		  SELECT id, 7, ?::date, '203.0.113.9', ?, 443, false, 1, ?, ? FROM access_origins WHERE server_id = ? AND inbound = 'in-1'`,
			[]any{end.UTC().Format("2006-01-02"), dst, start, end, server}},
		{`INSERT INTO access_gaps (server_id, window_start, window_end, reason, lost) VALUES (?, ?, ?, 'queue_full', 3)`, []any{server, start, end}},
	} {
		if err := e.row(ctx, q.sql+` RETURNING 1`, q.args...).Scan(new(int)); err != nil && err.Error() != "sql: no rows in result set" {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
}

// 窗口登记 7 天、日汇总与缺口按数据保留设置（缺省 90 天）：40 天前的窗口被清而它的日汇总与缺口还在；100 天前的三样都清；近期的都留。
func TestPurgeRetentionPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	seedRetention(t, e, ctx, server, e.now.AddDate(0, 0, -40), "mid.test")
	seedRetention(t, e, ctx, server, e.now.AddDate(0, 0, -100), "ancient.test")
	seedRetention(t, e, ctx, server, e.now.Add(-time.Hour), "recent.test")

	for _, table := range RetentionTables {
		if _, err := e.svc.PurgeRetention(ctx, table, e.now, 100); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
	}
	for _, c := range []struct {
		q    string
		want int64
	}{
		{`SELECT count(*) FROM access_windows WHERE server_id = ?`, 1},
		{`SELECT count(*) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?)`, 2},
		{`SELECT count(*) FROM access_gaps WHERE server_id = ?`, 2},
		{`SELECT count(*) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst = 'ancient.test'`, 0},
		{`SELECT count(*) FROM access_daily WHERE origin_id IN (SELECT id FROM access_origins WHERE server_id = ?) AND dst = 'mid.test'`, 1},
	} {
		if got := e.count(t, ctx, c.q, server); got != c.want {
			t.Fatalf("%s：得 %d，期望 %d", c.q, got, c.want)
		}
	}
	if _, err := e.svc.PurgeRetention(ctx, "access_status", e.now, 10); err == nil {
		t.Fatal("不在清单里的表应报错")
	}
}

// 分批：batch 小于待删行数时一次只删 batch 行，返回值就是删的行数（任务靠它判断要不要再来一批）。
func TestPurgeRetentionBatchesPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	for i := 1; i <= 3; i++ {
		seedRetention(t, e, ctx, server, e.now.AddDate(0, 0, -100-i), "ancient"+string(rune('a'+i))+".test")
	}
	n, err := e.svc.PurgeRetention(ctx, "access_daily", e.now, 2)
	if err != nil || n != 2 {
		t.Fatalf("第一批应删 2 行：n=%d err=%v", n, err)
	}
	n, err = e.svc.PurgeRetention(ctx, "access_daily", e.now, 2)
	if err != nil || n != 1 {
		t.Fatalf("第二批应删 1 行：n=%d err=%v", n, err)
	}
}
