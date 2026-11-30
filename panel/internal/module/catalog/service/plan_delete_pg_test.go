package service

// 删除套餐（purge_plan，00175）的 PG 集成测试。

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// planRowCounts 数套餐本身与各子表还剩几行。
func planRowCounts(t *testing.T, ctx context.Context, e *env, id uuid.UUID) map[string]int64 {
	t.Helper()
	return map[string]int64{
		"plans":               scanInt64(t, ctx, e, `SELECT count(*) FROM plans WHERE id = ?`, id),
		"plan_versions":       scanInt64(t, ctx, e, `SELECT count(*) FROM plan_versions WHERE plan_id = ?`, id),
		"prices":              scanInt64(t, ctx, e, `SELECT count(*) FROM prices WHERE plan_id = ?`, id),
		"quota_definitions":   scanInt64(t, ctx, e, `SELECT count(*) FROM quota_definitions q JOIN plan_versions v ON v.id = q.plan_version_id WHERE v.plan_id = ?`, id),
		"plan_node_pools":     scanInt64(t, ctx, e, `SELECT count(*) FROM plan_node_pools WHERE plan_id = ?`, id),
		"plan_visible_groups": scanInt64(t, ctx, e, `SELECT count(*) FROM plan_visible_groups WHERE plan_id = ?`, id),
	}
}

func TestDeletePlanUnusedPG(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	e.svc.UsePoolGuard(&fakePoolGuard{})
	pool := seedPool(t, ctx, e, "active")
	group := seedGroup(t, ctx, e, uniqCode(t, "g"))
	plan := publishedPlan(t, ctx, e, publishedPlanOpts{Visibility: VisibilityGroup, VisibleGroupIDs: []uuid.UUID{group}, PoolIDs: []uuid.UUID{pool}})
	other := publishedPlan(t, ctx, e, publishedPlanOpts{Name: "留着的套餐"})

	before := planRowCounts(t, ctx, e, plan.ID)
	for k, n := range before {
		if n == 0 {
			t.Fatalf("夹具没建出 %s: %v", k, before)
		}
	}
	if err := e.svc.DeletePlan(ctx, plan.ID); err != nil {
		t.Fatal(err)
	}
	for k, n := range planRowCounts(t, ctx, e, plan.ID) {
		if n != 0 {
			t.Fatalf("删除后 %s 还剩 %d 行", k, n)
		}
	}
	if n := scanInt64(t, ctx, e, `SELECT count(*) FROM plans WHERE id = ?`, other.ID); n != 1 {
		t.Fatalf("别的套餐被误删: %d", n)
	}
	if n := scanInt64(t, ctx, e, `SELECT count(*) FROM audit_events WHERE action = 'plan.delete' AND resource_id = ? AND data->'before'->>'name' = ?`, plan.ID, plan.Name); n != 1 {
		t.Fatalf("审计 plan.delete 条数 %d", n)
	}
	if err := e.svc.DeletePlan(ctx, plan.ID); errCode(err) != errs.NotFound {
		t.Fatalf("再删一次应 404，得到 %v", err)
	}
}

// 任何外键指着套餐、版本或价格的表都挡删除（以后新加的表也算），公告与内容页的定向名单也挡：用本用例事务里新建的表模拟（测试结束随事务回滚）。
func TestDeletePlanInUsePG(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	cases := []struct{ name, ddl, ref string }{
		{"plan", `CREATE TABLE t_ref_plan (x uuid REFERENCES plans(id))`, `INSERT INTO t_ref_plan SELECT id FROM plans WHERE id = ?`},
		{"version", `CREATE TABLE t_ref_ver (x uuid REFERENCES plan_versions(id))`, `INSERT INTO t_ref_ver SELECT id FROM plan_versions WHERE plan_id = ?`},
		{"price", `CREATE TABLE t_ref_price (x uuid REFERENCES prices(id))`, `INSERT INTO t_ref_price SELECT id FROM prices WHERE plan_id = ?`},
		// 公告与内容页的定向名单没有外键，00179 起由 purge_plan 单独核对
		{"announcement", ``, `INSERT INTO announcements (title, body, target_plan_ids) VALUES ('定向公告', '只给这个套餐', ARRAY[?::uuid])`},
		{"content_page", ``, `INSERT INTO content_pages (slug, kind, version, title, body, visibility, status, target_plan_ids)
			SELECT 'pg-' || left(id::text, 8), 'page', 1, '定向页面', '只给这个套餐看的页面', 'authenticated', 'draft', jsonb_build_array(id::text)
			  FROM plans WHERE id = ?`},
	}
	for _, c := range cases {
		plan := publishedPlan(t, ctx, e, publishedPlanOpts{})
		if c.ddl != "" {
			if err := e.exec(ctx, c.ddl); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.exec(ctx, c.ref, plan.ID); err != nil {
			t.Fatal(err)
		}
		err := inSavepoint(t, ctx, e, "del_"+c.name, func() error { return e.svc.DeletePlan(ctx, plan.ID) })
		if err != ErrPlanInUse {
			t.Fatalf("%s: 期望 ErrPlanInUse，得到 %v", c.name, err)
		}
		if n := scanInt64(t, ctx, e, `SELECT count(*) FROM plans WHERE id = ?`, plan.ID); n != 1 {
			t.Fatalf("%s: 拒绝后套餐应还在", c.name)
		}
	}
}

func TestDeletePlanTrialPG(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	plan := publishedPlan(t, ctx, e, publishedPlanOpts{})
	if err := e.exec(ctx, `INSERT INTO settings (key, value) VALUES ('signup.trial_plan_id', to_jsonb(?::text))
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, plan.ID.String()); err != nil {
		t.Fatal(err)
	}
	err := inSavepoint(t, ctx, e, "del_trial", func() error { return e.svc.DeletePlan(ctx, plan.ID) })
	if err != ErrPlanIsTrial {
		t.Fatalf("期望 ErrPlanIsTrial，得到 %v", err)
	}
}
