package migrations

import (
	"context"
	"strings"
	"testing"
)

// 00187 把插槽键从 portal.* 改成 customer.*：先退回旧键造数（带自定义内容、关着的、改动时间），再 Up，
// 核对内容、开关、时间原样跟到新键上、旧键进不了库；再 Down、Up 一遍确认往返不丢内容。
func TestCustomerRenameKeepsSlotContent(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	transaction, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = transaction.Rollback() }()
	source, err := files.ReadFile("00187_customer_rename.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(source), "-- +goose Down")
	if !ok {
		t.Fatal("missing down migration")
	}
	exec := func(step, sql string) {
		t.Helper()
		if _, err := transaction.ExecContext(ctx, sql); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	exec("down", down)
	exec("seed", `DELETE FROM site_slots;
INSERT INTO site_slots (slot_key, content, enabled, updated_at) VALUES
  ('portal.login.notice', '<p>国庆活动：全场 8 折</p>', true, '2026-10-01 08:00:00+00'),
  ('portal.plans.notice', '<p>退换说明</p>', false, '2026-10-02 08:00:00+00')`)

	type slot struct {
		content, updated string
		enabled          bool
	}
	read := func() map[string]slot {
		t.Helper()
		rows, err := transaction.QueryContext(ctx, `SELECT slot_key, content, enabled, to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI') FROM site_slots`)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		got := map[string]slot{}
		for rows.Next() {
			var key string
			var s slot
			if err := rows.Scan(&key, &s.content, &s.enabled, &s.updated); err != nil {
				t.Fatal(err)
			}
			got[key] = s
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	login := slot{"<p>国庆活动：全场 8 折</p>", "2026-10-01 08:00", true}
	plans := slot{"<p>退换说明</p>", "2026-10-02 08:00", false}

	for _, step := range []struct {
		name, sql, prefix string
	}{
		{"up", up, "customer."},
		{"down again", down, "portal."},
		{"up again", up, "customer."},
	} {
		exec(step.name, step.sql)
		got := read()
		want := map[string]slot{step.prefix + "login.notice": login, step.prefix + "plans.notice": plans}
		if len(got) != len(want) || got[step.prefix+"login.notice"] != login || got[step.prefix+"plans.notice"] != plans {
			t.Fatalf("%s: slots = %+v, want %+v", step.name, got, want)
		}
	}

	// 新约束只认新键：旧键再也进不了库（旧页面、旧代码写不进来）
	if _, err := transaction.ExecContext(ctx, `SAVEPOINT old_key`); err != nil {
		t.Fatal(err)
	}
	if _, err := transaction.ExecContext(ctx, `INSERT INTO site_slots (slot_key) VALUES ('portal.home.banner')`); err == nil {
		t.Fatal("old slot key accepted after the rename")
	}
	if _, err := transaction.ExecContext(ctx, `ROLLBACK TO SAVEPOINT old_key`); err != nil {
		t.Fatal(err)
	}
	exec("new key", `INSERT INTO site_slots (slot_key) VALUES ('customer.home.banner')`)
}
