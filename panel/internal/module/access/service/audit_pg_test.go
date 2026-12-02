package service

// 分流规则审计（audit.go）与它的守卫、清理函数（迁移 00208）的 PostgreSQL 集成测试。

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
)

// execRow 执行一条语句；不返回行的语句按成功处理。
func (e *env) execRow(t *testing.T, ctx context.Context, q string, args ...any) error {
	t.Helper()
	err := e.row(ctx, q, args...).Scan(new(any))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func TestAuditIngestIdempotentAndReadsPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	ids, err := e.svc.EnsureAuditNames(ctx, []string{"PG-BT", "pg-bt", " 广告PG "})
	if err != nil {
		t.Fatal(err)
	}
	bt, ad := ids["pg-bt"], ids["广告pg"]
	if len(ids) != 2 || bt == 0 || ad == 0 {
		t.Fatalf("登记不对：%v", ids)
	}
	again, err := e.svc.EnsureAuditNames(ctx, []string{"Pg-Bt"})
	if err != nil || again["pg-bt"] != bt {
		t.Fatalf("同名不分大小写应沿用原编号：%v %v", again, err)
	}
	if names, err := e.svc.AuditNamesByID(ctx, []int64{bt}); err != nil || names[bt] != "PG-BT" {
		t.Fatalf("应保留第一次登记的写法：%v %v", names, err)
	}
	for _, bad := range []string{strings.Repeat("x", 33), "a\tb", ""} {
		if _, err := e.svc.EnsureAuditNames(ctx, []string{bad}); err == nil {
			t.Fatalf("审计名 %q 应拒绝", bad)
		}
	}

	hits := []AuditHit{
		{NodeUID: 7, AuditID: bt, Hits: 2},
		{NodeUID: 7, AuditID: bt, Hits: 1},         // 同键合并
		{NodeUID: 8, AuditID: ad, Hits: 4},         //
		{NodeUID: 9, AuditID: 1 << 40, Hits: 5},    // 登记表里没有：入库时滤掉
		{NodeUID: 0, AuditID: bt, Hits: 5},         // 不合规：跳过
		{NodeUID: 7, AuditID: bt, Hits: 1<<40 + 1}, // 次数过大：跳过
		{NodeUID: 7, AuditID: bt, Hits: 0},         // 次数为 0：跳过
	}
	skipped, err := e.svc.IngestAudit(ctx, server, "r1", hits)
	if err != nil || skipped != 3 {
		t.Fatalf("入账：skipped=%d err=%v", skipped, err)
	}
	if _, err := e.svc.IngestAudit(ctx, server, "r1", hits); err != nil { // 重发：不重复计数
		t.Fatal(err)
	}
	if got := e.count(t, ctx, `SELECT coalesce(sum(hits), 0) FROM audit_daily WHERE server_id = ?`, server); got != 7 {
		t.Fatalf("命中合计 %d，期望 7（重发不该重复计）", got)
	}
	if got := e.count(t, ctx, `SELECT hits FROM audit_reports WHERE server_id = ? AND report_id = 'r1'`, server); got != 3 {
		t.Fatalf("上报登记的条数 %d，期望合并后的 3（未登记的编号在入库时才滤掉）", got)
	}
	if _, err := e.svc.IngestAudit(ctx, server, "r2", []AuditHit{{NodeUID: 7, AuditID: bt, Hits: 10}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", strings.Repeat("r", 65)} {
		if _, err := e.svc.IngestAudit(ctx, server, id, nil); !errors.Is(err, ErrAuditInvalid) {
			t.Fatalf("report_id %q 应整份不合规：%v", id, err)
		}
	}
	if _, err := e.svc.IngestAudit(ctx, server, "big", make([]AuditHit, MaxAuditHits+1)); !errors.Is(err, ErrAuditInvalid) {
		t.Fatalf("超过条数上限应整份不合规：%v", err)
	}

	days, err := e.svc.AuditDaysForUIDs(ctx, []int64{7, 8}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 2 || days[0].Name != "PG-BT" || days[0].Hits != 13 || days[1].Name != "广告PG" || days[1].Hits != 4 {
		t.Fatalf("按账号读不对：%+v", days)
	}
	if _, err := e.svc.AuditDaysForUIDs(ctx, []int64{7}, MaxAuditDays+1); err == nil {
		t.Fatal("超过保留期的天数应拒绝")
	}
	rules, err := e.svc.AuditRules(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	var btRule *AuditRule
	for i := range rules {
		if rules[i].Name == "PG-BT" {
			btRule = &rules[i]
		}
	}
	if btRule == nil || btRule.Hits != 13 || btRule.UIDs != 1 || len(btRule.Top) != 1 || btRule.Top[0].NodeUID != 7 || btRule.Top[0].Hits != 13 {
		t.Fatalf("防御中心汇总不对：%+v", rules)
	}

	// 一个审计名下 12 份订阅（订阅 100+i 命中 i 次）：总数与订阅数按全部 12 份算，Top 只给命中最多的 10 份、多的在前
	many := make([]AuditHit, 0, 12)
	for i := 1; i <= 12; i++ {
		many = append(many, AuditHit{NodeUID: int64(100 + i), AuditID: ad, Hits: uint64(i)})
	}
	if _, err := e.svc.IngestAudit(ctx, server, "r-many", many); err != nil {
		t.Fatal(err)
	}
	if rules, err = e.svc.AuditRules(ctx, 7); err != nil {
		t.Fatal(err)
	}
	var adRule *AuditRule
	for i := range rules {
		if rules[i].Name == "广告PG" {
			adRule = &rules[i]
		}
	}
	if adRule == nil || adRule.Hits != 4+78 || adRule.UIDs != 13 || len(adRule.Top) != AuditTopN {
		t.Fatalf("多订阅的汇总不对：%+v", adRule)
	}
	if adRule.Top[0].NodeUID != 112 || adRule.Top[0].Hits != 12 || adRule.Top[8].NodeUID != 8 || adRule.Top[9].NodeUID != 104 || adRule.Top[9].Hits != 4 {
		t.Fatalf("Top 应是命中最多的 10 份、多的在前、同次数按订阅号：%+v", adRule.Top)
	}
	if rules[0].Name != "广告PG" {
		t.Fatalf("命中多的审计名应在前：%+v", rules)
	}
}

// 追加写守卫（00208）：上报登记不许改不许删，日汇总可以累加、不许删；清理只能走库函数。
func TestAuditTablesGuardedPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	ids, err := e.svc.EnsureAuditNames(ctx, []string{"pg-guard"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.IngestAudit(ctx, server, "g1", []AuditHit{{NodeUID: 7, AuditID: ids["pg-guard"], Hits: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.IngestAudit(ctx, server, "g2", []AuditHit{{NodeUID: 7, AuditID: ids["pg-guard"], Hits: 2}}); err != nil {
		t.Fatalf("同一天再入账要累加（UPDATE），不该被守卫拦：%v", err)
	}
	// 按触发器的原话认（deny_mutation / deny_delete，00001），不和别的 restrict_violation 混
	for q, want := range map[string]string{
		`UPDATE audit_reports SET hits = hits WHERE server_id = ?`: "audit_reports 是只追加的表",
		`DELETE FROM audit_reports WHERE server_id = ?`:            "audit_reports 是只追加的表",
		`DELETE FROM audit_daily WHERE server_id = ?`:              "audit_daily 不允许删除",
	} {
		if err := e.execRow(t, ctx, `SAVEPOINT guard`); err != nil {
			t.Fatal(err)
		}
		err := e.execRow(t, ctx, q, server)
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "SQLSTATE 23001") {
			t.Fatalf("%s：应被守卫拒绝（%s），得 %v", q, want, err)
		}
		if err := e.execRow(t, ctx, `ROLLBACK TO SAVEPOINT guard`); err != nil {
			t.Fatal(err)
		}
	}
	if got := e.count(t, ctx, `SELECT sum(hits) FROM audit_daily WHERE server_id = ?`, server); got != 3 {
		t.Fatalf("日汇总 %d，期望 3", got)
	}
}

// 保留期：上报登记 35 天、日汇总 90 天；库函数的下限不让调用方借更晚的截止时间删近期的。
func TestAuditRetentionPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	ids, err := e.svc.EnsureAuditNames(ctx, []string{"pg-保留"})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["pg-保留"]
	day := func(n int) string { return e.now.AddDate(0, 0, -n).Format("2006-01-02") }
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO audit_reports (server_id, report_id, hits, received_at) VALUES (?, 'old', 1, ?)`, []any{server, e.now.AddDate(0, 0, -36)}},
		{`INSERT INTO audit_reports (server_id, report_id, hits, received_at) VALUES (?, 'mid', 1, ?)`, []any{server, e.now.AddDate(0, 0, -34)}},
		{`INSERT INTO audit_reports (server_id, report_id, hits, received_at) VALUES (?, 'new', 1, ?)`, []any{server, e.now}},
		{`INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES (7, ?::date, ?, ?, 1)`, []any{day(92), id, server}},
		{`INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES (8, ?::date, ?, ?, 1)`, []any{day(92), id, server}},
		// 边界：90 天前那天是第 90 天，留着（改成 <= 就会删掉）；91 天前删、89 天前留
		{`INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES (7, ?::date, ?, ?, 1)`, []any{day(91), id, server}},
		{`INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES (7, ?::date, ?, ?, 1)`, []any{day(90), id, server}},
		{`INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES (7, ?::date, ?, ?, 1)`, []any{day(89), id, server}},
		{`INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES (7, ?::date, ?, ?, 1)`, []any{day(0), id, server}},
	} {
		if err := e.execRow(t, ctx, q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	// 一批只删一行：返回值就是删的行数，任务靠它判断要不要再来一批
	if n, err := e.svc.PurgeRetention(ctx, "audit_daily", e.now, 1); err != nil || n != 1 {
		t.Fatalf("第一批应删 1 行：n=%d err=%v", n, err)
	}
	for _, table := range []string{"audit_reports", "audit_daily"} {
		if _, err := e.svc.PurgeRetention(ctx, table, e.now, 100); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
	}
	if got := e.count(t, ctx, `SELECT count(*) FROM audit_reports WHERE server_id = ?`, server); got != 2 {
		t.Fatalf("上报登记剩 %d，期望 2（35 天内的留着）", got)
	}
	if got := e.count(t, ctx, `SELECT count(*) FROM audit_daily WHERE server_id = ?`, server); got != 3 {
		t.Fatalf("日汇总剩 %d，期望 3（第 90、89 天与今天留着）", got)
	}
	if got := e.count(t, ctx, `SELECT count(*) FROM audit_daily WHERE server_id = ? AND day IN (?::date, ?::date)`, server, day(90), day(89)); got != 2 {
		t.Fatalf("第 90、89 天应留着，剩 %d 行", got)
	}
	// 直接调库函数传「现在」作截止：下限把它收回到 35 / 90 天前，近期的一行也不删
	for _, fn := range []string{"purge_audit_reports", "purge_audit_daily"} {
		if got := e.count(t, ctx, `SELECT `+fn+`(now(), 100)`); got != 0 {
			t.Fatalf("%s 传现在作截止删了 %d 行，下限没守住", fn, got)
		}
	}
}
