package service

// 拉取日志的 PG 集成测试：保留期清理、只追加、库函数的截止下限与批量范围、最近一条的时间、客户端断开后照写。

import (
	"context"
	"testing"
	"time"
)

func TestPurgeFetchLogs(t *testing.T) {
	de := newDeliveryEnv(t, true)
	ctx := de.txCtx()
	for range 3 {
		de.exec(t, ctx, `INSERT INTO subscription_fetch_log (ua_family, result, fetched_at)
			VALUES ('purge-test-old', 'not_found', now() - interval '40 days')`)
	}
	for range 2 {
		de.exec(t, ctx, `INSERT INTO subscription_fetch_log (ua_family, result, fetched_at)
			VALUES ('purge-test-new', 'not_found', now() - interval '10 days')`)
	}
	const oldQ = `SELECT count(*) FROM subscription_fetch_log WHERE fetched_at < now() - interval '31 days'`
	const batch = 5000
	before := countRows(t, de.env, ctx, oldQ)
	if before < 3 || before > batch {
		t.Fatalf("库里超过 31 天的行 %d，不在本用例假设的范围", before)
	}
	n, err := de.svc.PurgeFetchLogs(ctx, batch)
	if err != nil {
		t.Fatalf("第一次清理: %v", err)
	}
	if n != int64(before) {
		t.Fatalf("删了 %d 行，想要 %d", n, before)
	}
	if left := countRows(t, de.env, ctx, oldQ); left != 0 {
		t.Fatalf("还剩 %d 行超过 31 天", left)
	}
	if kept := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_fetch_log WHERE ua_family = 'purge-test-new'`); kept != 2 {
		t.Fatalf("10 天前的行剩 %d，想要 2", kept)
	}
	if n, err := de.svc.PurgeFetchLogs(ctx, batch); err != nil || n != 0 {
		t.Fatalf("第二次清理: n=%d err=%v", n, err)
	}
}

func TestFetchLogAppendOnly(t *testing.T) {
	de := newDeliveryEnv(t, true)
	for name, q := range map[string]string{
		"改": `UPDATE subscription_fetch_log SET result = 'ok'`,
		"删": `DELETE FROM subscription_fetch_log`,
	} {
		// 报错会让事务作废，各用一个
		ctx := de.txCtx()
		de.exec(t, ctx, `INSERT INTO subscription_fetch_log (ua_family, result) VALUES ('append-only', 'not_found')`)
		if err := de.rawExec(ctx, q); err == nil {
			t.Fatalf("%s 拉取日志应被拒绝", name)
		}
	}
}

func TestPurgeFunctionFloor(t *testing.T) {
	de := newDeliveryEnv(t, true)
	ctx := de.txCtx()
	de.exec(t, ctx, `INSERT INTO subscription_fetch_log (ua_family, result, fetched_at)
		VALUES ('purge-floor', 'not_found', now() - interval '3 days')`)
	before := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_fetch_log WHERE fetched_at < now() - interval '7 days'`)
	var n int
	// 截止时间传「现在」也只删 7 天以前的（库函数的闸，00186 起与设置的下限一致）
	if err := de.row(ctx, `SELECT purge_subscription_fetch_log(now(), 10000)`).Scan(&n); err != nil {
		t.Fatalf("调库函数: %v", err)
	}
	if n != before {
		t.Fatalf("删了 %d 行，想要 %d（只该删 7 天以前的）", n, before)
	}
	if kept := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_fetch_log WHERE ua_family = 'purge-floor'`); kept != 1 {
		t.Fatalf("3 天前的行剩 %d，想要 1", kept)
	}

	bad := de.txCtx()
	if err := de.row(bad, `SELECT purge_subscription_fetch_log(now(), 0)`).Scan(&n); err == nil {
		t.Fatal("每批 0 行应报错")
	}
}

// 客户端已断开（请求 ctx 已取消）时拉取日志照样写进去：扫描与旧链接拉取多是发完就断（11-14 审计 S2）。
func TestLogFetchSurvivesClientCancel(t *testing.T) {
	de := newDeliveryEnv(t, true)
	base := de.txCtx()
	ctx, cancel := context.WithCancel(base)
	cancel()
	de.svc.logFetch(ctx, de.svc.delivery, fetchEntry{result: FetchNotFound, family: "cancel-test"})
	if n := countRows(t, de.env, base, `SELECT count(*) FROM subscription_fetch_log WHERE ua_family = 'cancel-test'`); n != 1 {
		t.Fatalf("取消后的拉取日志有 %d 行，想要 1", n)
	}
}

// 系统状态「订阅拉取」读最近一条的时间：空表时 max 回 NULL，要回 nil 而不是报错。
func TestLatestFetchAt(t *testing.T) {
	de := newDeliveryEnv(t, false)
	ctx := de.txCtx()
	// 日志只追加，在本用例的事务里临时跳过守卫清空（测试结束整体回滚，不影响别的用例）
	de.exec(t, ctx, `SET LOCAL session_replication_role = replica`)
	de.exec(t, ctx, `DELETE FROM subscription_fetch_log`)
	de.exec(t, ctx, `SET LOCAL session_replication_role = origin`)

	at, err := de.svc.LatestFetchAt(ctx)
	if err != nil {
		t.Fatalf("空日志: %v", err)
	}
	if at != nil {
		t.Fatalf("空日志应回 nil，得到 %v", *at)
	}

	want := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	de.exec(t, ctx, `INSERT INTO subscription_fetch_log (ua_family, result, fetched_at) VALUES ('latest-old', 'not_found', ?)`, want.Add(-time.Hour))
	de.exec(t, ctx, `INSERT INTO subscription_fetch_log (ua_family, result, fetched_at) VALUES ('latest-new', 'not_found', ?)`, want)
	at, err = de.svc.LatestFetchAt(ctx)
	if err != nil {
		t.Fatalf("有日志: %v", err)
	}
	if at == nil || !at.Equal(want) {
		t.Fatalf("最近一条应为 %v，得到 %v", want, at)
	}
}
