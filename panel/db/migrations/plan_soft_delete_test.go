package migrations

import (
	"context"
	"strings"
	"testing"
)

// 00194：00113 把已归档的套餐改成了「草稿 + 带当前版本」，这里把它们转成已删除（待拍板清单第 36 项），
// 关掉新购、续费、换入并隐藏；从没发布过的普通草稿与在售套餐不动。
func TestPlanSoftDeleteConvertsArchivedDrafts(t *testing.T) {
	ctx := context.Background()
	db := openTestDB(t)
	if err := Up(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	source, err := files.ReadFile("00194_catalog_plan_soft_delete.sql")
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
	exec(down)
	// 归档过的：00113 改成草稿、留着当前版本，续费开关还开着（原站点的库跑的是没关续费的旧版 00113）
	exec(`INSERT INTO plans (code, name, kind, allow_new_purchase, allow_renewal) VALUES ('mig-del-archived', '归档过的', 'subscription', false, true)`)
	exec(`INSERT INTO plan_versions (plan_id, version) SELECT id, 1 FROM plans WHERE code = 'mig-del-archived'`)
	exec(`UPDATE plans p SET current_version_id = v.id FROM plan_versions v WHERE v.plan_id = p.id AND p.code = 'mig-del-archived'`)
	exec(`INSERT INTO plans (code, name, kind) VALUES ('mig-del-draft', '没发布过的草稿', 'subscription')`)
	exec(`INSERT INTO plans (code, name, kind, visibility) VALUES ('mig-del-active', '在售的', 'subscription', 'public')`)
	exec(`INSERT INTO plan_versions (plan_id, version) SELECT id, 1 FROM plans WHERE code = 'mig-del-active'`)
	exec(`UPDATE plans p SET current_version_id = v.id, status = 'active' FROM plan_versions v WHERE v.plan_id = p.id AND p.code = 'mig-del-active'`)
	exec(up)

	for code, want := range map[string]bool{"mig-del-archived": true, "mig-del-draft": false, "mig-del-active": false} {
		var deleted, closed bool
		if err := tx.QueryRowContext(ctx, `SELECT deleted_at IS NOT NULL,
			NOT allow_new_purchase AND NOT allow_renewal AND NOT allow_upgrade AND visibility = 'hidden'
			FROM plans WHERE code = $1`, code).Scan(&deleted, &closed); err != nil {
			t.Fatal(err)
		}
		if deleted != want || (want && !closed) {
			t.Fatalf("%s：deleted=%v closed=%v，期望 deleted=%v 且已删除的全关", code, deleted, closed, want)
		}
	}
	// 库里钉住：已删除的套餐不能再打开续费
	if _, err := tx.ExecContext(ctx, `SAVEPOINT reopen`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE plans SET allow_renewal = true WHERE code = 'mig-del-archived'`); err == nil {
		t.Fatal("已删除的套餐打开续费应被 plans_deleted_closed 拒绝")
	}
}
