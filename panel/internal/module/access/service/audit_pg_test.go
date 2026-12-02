package service

// 分流规则审计（audit.go）的 PostgreSQL 集成测试。

import (
	"errors"
	"strings"
	"testing"
)

func TestAuditIngestIdempotentAndReadsPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	ids, err := e.svc.EnsureAuditNames(ctx, []string{"BT", "bt", "广告"})
	if err != nil {
		t.Fatal(err)
	}
	bt, ad := ids["bt"], ids["广告"]
	if len(ids) != 2 || bt == 0 || ad == 0 {
		t.Fatalf("登记不对：%v", ids)
	}
	again, err := e.svc.EnsureAuditNames(ctx, []string{"Bt"})
	if err != nil || again["bt"] != bt {
		t.Fatalf("同名不分大小写应沿用原编号：%v %v", again, err)
	}
	if _, err := e.svc.EnsureAuditNames(ctx, []string{strings.Repeat("x", 33)}); err == nil {
		t.Fatal("超长审计名应拒绝")
	}

	hits := []AuditHit{
		{NodeUID: 7, AuditID: bt, Hits: 2},
		{NodeUID: 7, AuditID: bt, Hits: 1},     // 同键合并
		{NodeUID: 8, AuditID: ad, Hits: 4},     //
		{NodeUID: 9, AuditID: 999999, Hits: 5}, // 登记表里没有：丢弃
		{NodeUID: 0, AuditID: bt, Hits: 5},     // 不合规：跳过
	}
	if err := e.svc.IngestAudit(ctx, server, "r1", hits); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.IngestAudit(ctx, server, "r1", hits); err != nil { // 重发：不重复计数
		t.Fatal(err)
	}
	if got := e.count(t, ctx, `SELECT coalesce(sum(hits), 0) FROM audit_daily WHERE server_id = ?`, server); got != 7 {
		t.Fatalf("命中合计 %d，期望 7", got)
	}
	if err := e.svc.IngestAudit(ctx, server, "r2", []AuditHit{{NodeUID: 7, AuditID: bt, Hits: 10}}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.IngestAudit(ctx, server, "", nil); !errors.Is(err, ErrAuditInvalid) {
		t.Fatalf("空 report_id 应不合规：%v", err)
	}

	days, err := e.svc.AuditDaysForUIDs(ctx, []int64{7, 8}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 2 || days[0].Name != "BT" || days[0].Hits != 13 || days[1].Name != "广告" || days[1].Hits != 4 {
		t.Fatalf("按账号读不对：%+v", days)
	}
	if _, err := e.svc.AuditDaysForUIDs(ctx, []int64{7}, 91); err == nil {
		t.Fatal("超过 90 天应拒绝")
	}
	rules, err := e.svc.AuditRules(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	var btRule *AuditRule
	for i := range rules {
		if rules[i].Name == "BT" {
			btRule = &rules[i]
		}
	}
	if btRule == nil || btRule.Hits != 13 || btRule.UIDs != 1 || len(btRule.Top) != 1 || btRule.Top[0].NodeUID != 7 {
		t.Fatalf("安全中心汇总不对：%+v", rules)
	}
}

// 保留期：上报登记 35 天、日汇总 90 天。
func TestAuditRetentionPG(t *testing.T) {
	e, ctx, server := newEnv(t)
	ids, err := e.svc.EnsureAuditNames(ctx, []string{"保留"})
	if err != nil {
		t.Fatal(err)
	}
	id := ids["保留"]
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO audit_reports (server_id, report_id, hits, received_at) VALUES (?, 'old', 1, ?)`, []any{server, e.now.AddDate(0, 0, -40)}},
		{`INSERT INTO audit_reports (server_id, report_id, hits, received_at) VALUES (?, 'new', 1, ?)`, []any{server, e.now}},
		{`INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES (7, ?::date, ?, ?, 1)`, []any{e.now.AddDate(0, 0, -100).Format("2006-01-02"), id, server}},
		{`INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES (7, ?::date, ?, ?, 1)`, []any{e.now.AddDate(0, 0, -40).Format("2006-01-02"), id, server}},
	} {
		if err := e.row(ctx, q.sql+` RETURNING 1`, q.args...).Scan(new(int)); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	for _, table := range []string{"audit_reports", "audit_daily"} {
		if _, err := e.svc.PurgeRetention(ctx, table, e.now, 100); err != nil {
			t.Fatalf("%s: %v", table, err)
		}
	}
	if got := e.count(t, ctx, `SELECT count(*) FROM audit_reports WHERE server_id = ?`, server); got != 1 {
		t.Fatalf("上报登记剩 %d，期望 1", got)
	}
	if got := e.count(t, ctx, `SELECT count(*) FROM audit_daily WHERE server_id = ?`, server); got != 1 {
		t.Fatalf("日汇总剩 %d，期望 1", got)
	}
}
