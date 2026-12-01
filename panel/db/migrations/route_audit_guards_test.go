package migrations

import (
	"context"
	"strings"
	"testing"
)

// 00206 在挂 deny_delete 之前清掉已彻底删除用户（purged_identities 有记录）名下保留订阅的 audit_daily 行：
// 这些行能经 node_uid → 订阅 → 账号对回那个人；挂上守卫之后就只能等 90 天过期。别人的行、找不到订阅的孤儿行不动。
// 在事务里先退 00206（Down），造数据，再执行 Up，结束回滚，不动维护库。
func TestRouteAuditGuardsPurgeResidue(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	source, err := files.ReadFile("00206_route_audit_guards.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	scan := func(q string, args []any, dest ...any) {
		t.Helper()
		if err := tx.QueryRowContext(ctx, q, args...).Scan(dest...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(down)

	var plan, server string
	var audit int64
	scan(`INSERT INTO plans (code, name, kind) VALUES ('mig-audit-residue', '审计残留', 'subscription') RETURNING id`, nil, &plan)
	exec(`INSERT INTO plan_versions (plan_id, version) VALUES ($1, 1)`, plan)
	exec(`UPDATE plans p SET current_version_id = v.id FROM plan_versions v WHERE v.plan_id = p.id AND p.id = $1`, plan)
	scan(`INSERT INTO servers (name) VALUES ('mig-audit-residue') RETURNING id`, nil, &server)
	scan(`INSERT INTO audit_names (name) VALUES ('mig-残留') RETURNING id`, nil, &audit)
	sub := func(email string) int64 {
		t.Helper()
		var user string
		var uid int64
		scan(`INSERT INTO users (email) VALUES ($1) RETURNING id`, []any{email}, &user)
		scan(`INSERT INTO subscriptions (user_id, plan_id, plan_version_id, current_period_start, current_period_end,
			snapshot_amount, snapshot_interval, snapshot_interval_count)
			SELECT $1, id, current_version_id, now(), now() + interval '4 days', 10, 'month', 1 FROM plans WHERE id = $2
			RETURNING node_uid`, []any{user, plan}, &uid)
		if strings.HasPrefix(email, "purged") {
			exec(`INSERT INTO purged_identities (email_hmac, purged_user_id, reason) VALUES (decode(repeat('cd', 32), 'hex'), $1, '迁移用例造的')`, user)
		}
		return uid
	}
	purged, kept := sub("purged-mig-audit@example.test"), sub("kept-mig-audit@example.test")
	orphan := kept + 1_000_000
	for _, uid := range []int64{purged, kept, orphan} {
		exec(`INSERT INTO audit_daily (node_uid, day, audit_id, server_id, hits) VALUES ($1, current_date, $2, $3, 3)`, uid, audit, server)
	}

	exec(up)
	for uid, want := range map[int64]int64{purged: 0, kept: 1, orphan: 1} {
		var n int64
		scan(`SELECT count(*) FROM audit_daily WHERE node_uid = $1`, []any{uid}, &n)
		if n != want {
			t.Fatalf("订阅号 %d 迁移后剩 %d 行，期望 %d（只清已彻底删除用户的）", uid, n, want)
		}
	}
	// 清残留在挂守卫之前：守卫照样挂上了
	exec(`SAVEPOINT guard`)
	if _, err := tx.ExecContext(ctx, `DELETE FROM audit_daily WHERE node_uid = $1`, kept); err == nil || !strings.Contains(err.Error(), "不允许删除") {
		t.Fatalf("迁移后 audit_daily 应禁删，得 %v", err)
	}
	exec(`ROLLBACK TO SAVEPOINT guard`)
	// 重跑（先退再进）结果一样
	exec(down)
	exec(up)
	var n int64
	scan(`SELECT count(*) FROM audit_daily WHERE node_uid IN ($1, $2, $3)`, []any{purged, kept, orphan}, &n)
	if n != 2 {
		t.Fatalf("重跑后剩 %d 行，期望 2", n)
	}
}
