package service

// 删除套餐的 PG 集成测试：没用过的物理删除（purge_plan，00175），用过的软删（00192）。

import (
	"context"
	"errors"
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
	// 预检试删一次再撤回：说会真删，数据一行不少
	pre, err := e.svc.PreviewPlanDelete(ctx, plan.ID)
	if err != nil || pre.Mode != DeletePurge || pre.Blocked {
		t.Fatalf("预检 %+v %v，期望 purge", pre, err)
	}
	for k, n := range planRowCounts(t, ctx, e, plan.ID) {
		if n != before[k] {
			t.Fatalf("预检后 %s 从 %d 行变成 %d 行", k, before[k], n)
		}
	}
	mode, err := e.svc.DeletePlan(ctx, plan.ID)
	if err != nil || mode != DeletePurge {
		t.Fatalf("删除 %q %v，期望 purge", mode, err)
	}
	for k, n := range planRowCounts(t, ctx, e, plan.ID) {
		if n != 0 {
			t.Fatalf("删除后 %s 还剩 %d 行", k, n)
		}
	}
	if n := scanInt64(t, ctx, e, `SELECT count(*) FROM plans WHERE id = ?`, other.ID); n != 1 {
		t.Fatalf("别的套餐被误删: %d", n)
	}
	if n := scanInt64(t, ctx, e, `SELECT count(*) FROM audit_events WHERE action = 'plan.delete' AND resource_id = ? AND data->'before'->>'name' = ? AND data->>'mode' = 'purge'`, plan.ID, plan.Name); n != 1 {
		t.Fatalf("审计 plan.delete 条数 %d", n)
	}
	if _, err := e.svc.DeletePlan(ctx, plan.ID); errCode(err) != errs.NotFound {
		t.Fatalf("再删一次应 404，得到 %v", err)
	}
}

// 任何外键指着套餐、版本或价格的表都算「用过」（以后新加的表也算），公告与内容页的定向名单也算：用本用例事务里新建的表模拟
// （测试结束随事务回滚）。用过的软删：行与子表都留着，预检说的方式与实际一致。
func TestDeletePlanInUseSoftDeletesPG(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, admin := seedAdmin(t, ctx, e)
	cases := []struct{ name, ddl, ref string }{
		{"plan", `CREATE TABLE t_ref_plan (x uuid REFERENCES plans(id))`, `INSERT INTO t_ref_plan SELECT id FROM plans WHERE id = ?`},
		{"version", `CREATE TABLE t_ref_ver (x uuid REFERENCES plan_versions(id))`, `INSERT INTO t_ref_ver SELECT id FROM plan_versions WHERE plan_id = ?`},
		{"price", `CREATE TABLE t_ref_price (x uuid REFERENCES prices(id))`, `INSERT INTO t_ref_price SELECT id FROM prices WHERE plan_id = ?`},
		// 公告与内容页的定向名单没有外键，00200（原号 00179）起由 purge_plan 单独核对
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
		before := planRowCounts(t, ctx, e, plan.ID)
		pre, err := e.svc.PreviewPlanDelete(ctx, plan.ID)
		if err != nil || pre.Mode != DeleteSoft {
			t.Fatalf("%s: 预检 %+v %v，期望 soft", c.name, pre, err)
		}
		mode, err := e.svc.DeletePlan(ctx, plan.ID)
		if err != nil || mode != DeleteSoft {
			t.Fatalf("%s: 删除 %q %v，期望 soft", c.name, mode, err)
		}
		for k, n := range planRowCounts(t, ctx, e, plan.ID) {
			if n != before[k] {
				t.Fatalf("%s: 软删后 %s 从 %d 行变成 %d 行", c.name, k, before[k], n)
			}
		}
		var closed bool
		if err := e.row(ctx, `SELECT deleted_at IS NOT NULL AND deleted_by = ? AND NOT allow_new_purchase AND NOT allow_renewal
			AND NOT allow_upgrade AND visibility = 'hidden' FROM plans WHERE id = ?`, admin, plan.ID).Scan(&closed); err != nil || !closed {
			t.Fatalf("%s: 软删后应关掉新购、续费、换入并隐藏、记下删除人：%v %v", c.name, closed, err)
		}
	}
}

// 软删以后：默认列表不见、筛「已删除」看得到并带删除人；后台不能再改、不能再删；按 id 读（订单、账本、礼品卡显示名字用的口径）照常有原名；
// 老用户续费被拒、新购换入叠加与后台开单都当不存在；用户端目录不出现。
func TestDeletedPlanBehaviourPG(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, admin := seedAdmin(t, ctx, e)
	uid := seedUser(t, ctx, e, nil)
	plan := publishedPlan(t, ctx, e, publishedPlanOpts{Name: "要删的套餐"})
	if err := e.exec(ctx, `CREATE TABLE t_ref_plan (x uuid REFERENCES plans(id))`); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `INSERT INTO t_ref_plan VALUES (?)`, plan.ID); err != nil {
		t.Fatal(err)
	}
	if mode, err := e.svc.DeletePlan(ctx, plan.ID); err != nil || mode != DeleteSoft {
		t.Fatalf("删除 %q %v", mode, err)
	}

	live, err := e.svc.ListPlans(ctx, PlanFilter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range live {
		if p.ID == plan.ID {
			t.Fatal("默认列表不应再有已删除的套餐")
		}
	}
	gone, err := e.svc.ListPlans(ctx, PlanFilter{Deleted: true})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range gone {
		if p.ID == plan.ID {
			found = true
			if p.DeletedAt == nil || p.DeletedByEmail == nil || *p.DeletedByEmail != e.users.emails[admin] {
				t.Fatalf("已删除列表缺删除时间或删除人：%+v", p.Plan)
			}
		}
	}
	if !found {
		t.Fatal("筛「已删除」应看得到它")
	}

	byID, err := e.svc.PlansByIDs(ctx, []uuid.UUID{plan.ID})
	if err != nil || byID[plan.ID].Name != "要删的套餐" {
		t.Fatalf("按 id 读应照常给原名：%+v %v", byID[plan.ID], err)
	}

	price := plan.Prices[0].ID
	offerErr := func(req OfferRequest) error { _, err := e.svc.Offer(ctx, price, req); return err }
	if err := offerErr(OfferRequest{Use: UseRenewal, UserID: &uid, PlanID: &plan.ID}); !errors.Is(err, ErrPlanDeletedRenewal) {
		t.Fatalf("续费已删除的套餐应拒绝，得到 %v", err)
	}
	for _, req := range []OfferRequest{
		{Use: UseNew, UserID: &uid},
		{Use: UseChange, UserID: &uid},
		{Use: UseNew, UserID: &uid, Manual: true},
	} {
		if err := offerErr(req); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%+v 应当不存在，得到 %v", req, err)
		}
	}
	cat, err := e.svc.CustomerCatalog(ctx, &uid)
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range cat {
		if o.Plan.ID == plan.ID {
			t.Fatal("用户端目录不应出现已删除的套餐")
		}
	}

	if _, err := e.svc.UpdateSales(ctx, plan.ID, SalesUpdate{ExpectedRowVersion: plan.RowVersion + 1, Sales: SalesInput{
		Visibility: VisibilityPublic, AllowNewPurchase: true, AllowRenewal: true,
	}}); !errors.Is(err, ErrPlanDeleted) {
		t.Fatalf("已删除的套餐不能再改，得到 %v", err)
	}
	if _, err := e.svc.DeletePlan(ctx, plan.ID); !errors.Is(err, ErrPlanDeleted) {
		t.Fatalf("已删除的套餐不能再删，得到 %v", err)
	}
	if _, err := e.svc.PreviewPlanDelete(ctx, plan.ID); !errors.Is(err, ErrPlanDeleted) {
		t.Fatalf("已删除的套餐预检应拒绝，得到 %v", err)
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
	pre, err := e.svc.PreviewPlanDelete(ctx, plan.ID)
	if err != nil || !pre.Blocked || pre.Fix != FixTrialPlan || pre.Reason == "" {
		t.Fatalf("预检应说删不掉、去注册设置改：%+v %v", pre, err)
	}
	if _, err := e.svc.DeletePlan(ctx, plan.ID); !errors.Is(err, ErrPlanIsTrial) {
		t.Fatalf("期望 ErrPlanIsTrial，得到 %v", err)
	}
	var deleted bool
	if err := e.row(ctx, `SELECT deleted_at IS NOT NULL FROM plans WHERE id = ?`, plan.ID).Scan(&deleted); err != nil || deleted {
		t.Fatalf("试用套餐不应被软删：%v %v", deleted, err)
	}
}

// 已删除套餐的绑定不算「被 N 个套餐使用」、不挡删池；删池时 ReleaseDeletedPoolBindings 只删已删除套餐的绑定（PR #79 审查应改 7）。
func TestDeletedPlanPoolBindingsPG(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	e.svc.UsePoolGuard(&fakePoolGuard{})
	pool := seedPool(t, ctx, e, "active")
	gone := publishedPlan(t, ctx, e, publishedPlanOpts{Name: "删掉的套餐", PoolIDs: []uuid.UUID{pool}})
	if err := e.exec(ctx, `CREATE TABLE t_ref_plan (x uuid REFERENCES plans(id))`); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `INSERT INTO t_ref_plan VALUES (?)`, gone.ID); err != nil {
		t.Fatal(err)
	}
	if mode, err := e.svc.DeletePlan(ctx, gone.ID); err != nil || mode != DeleteSoft {
		t.Fatalf("删除 %q %v，期望 soft", mode, err)
	}
	usage, err := e.svc.PoolUsage(ctx, []uuid.UUID{pool})
	if err != nil {
		t.Fatal(err)
	}
	if u := usage[pool]; u.Plans != 0 || len(u.PlanNames) != 0 || len(u.Bindings) != 1 || u.Bindings[0].PlanID != gone.ID || u.Bindings[0].OnSale {
		t.Fatalf("只剩已删除套餐绑着时 Plans 应为 0、Bindings 仍列出它：%+v", u)
	}

	live := publishedPlan(t, ctx, e, publishedPlanOpts{Name: "在售套餐", PoolIDs: []uuid.UUID{pool}})
	if usage, err = e.svc.PoolUsage(ctx, []uuid.UUID{pool}); err != nil || usage[pool].Plans != 1 || usage[pool].PlanNames[0] != "在售套餐" {
		t.Fatalf("在售套餐照算：%+v %v", usage[pool], err)
	}
	released, err := e.svc.ReleaseDeletedPoolBindings(ctx, pool)
	if err != nil || len(released) != 1 || released[0] != gone.ID {
		t.Fatalf("应只放掉已删除套餐的绑定：%v %v", released, err)
	}
	var n int
	var left uuid.UUID
	if err := e.row(ctx, `SELECT count(*), min(plan_id::text)::uuid FROM plan_node_pools WHERE pool_id = ?`, pool).Scan(&n, &left); err != nil {
		t.Fatal(err)
	}
	if n != 1 || left != live.ID {
		t.Fatalf("在售套餐的绑定该留着：%d %v", n, left)
	}
}
