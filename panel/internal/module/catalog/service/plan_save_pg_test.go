package service

// 详情页一次保存（SavePlan）的 PG 测试：只写变了的块、冲突与整笔回滚、用量直接发布、首次上架过线路检查、同步老用户。

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// fakeSubSync 记下被调的套餐与版本，返回固定的切换数。
type fakeSubSync struct {
	plan, version uuid.UUID
	calls, n      int
}

func (f *fakeSubSync) SyncPlanVersion(_ context.Context, planID, versionID uuid.UUID) (int, error) {
	f.calls++
	f.plan, f.version = planID, versionID
	return f.n, nil
}

// saveFrom 把详情原样转成一次「什么都没改」的保存。
func saveFrom(d PlanDetail) PlanSave {
	in := PlanSave{
		ExpectedRowVersion: d.RowVersion,
		Name:               d.Name,
		Description:        d.Description,
		Sales: SalesInput{
			Visibility:       d.Visibility,
			VisibleGroupIDs:  d.VisibleGroupIDs,
			AllowNewPurchase: d.AllowNewPurchase,
			AllowRenewal:     d.AllowRenewal,
			AllowUpgrade:     d.AllowUpgrade,
			Recommended:      d.Recommended,
		},
		Usage:   UsageInput{TrafficBytes: d.TrafficBytes, MaxDevices: d.MaxDevices, MaxConns: d.MaxConns, ThrottleKbps: d.ThrottleKbps},
		PoolIDs: d.PoolIDs,
		Boosts:  d.Boosts,
	}
	if d.ResetPrice != nil {
		in.Reset = &ResetInput{Price: *d.ResetPrice, Limit: d.ResetLimit}
	}
	for _, p := range d.Prices {
		if p.Status != "active" {
			continue
		}
		if d.Kind == KindOneTime {
			in.OneTime = &OneTimeInput{UnitAmount: p.UnitAmount, ValidityDays: p.ValidityDays}
			continue
		}
		amount := p.UnitAmount
		in.Tiers = append(in.Tiers, TierChange{BillingInterval: p.BillingInterval, IntervalCount: p.IntervalCount, UnitAmount: &amount})
	}
	return in
}

func TestSavePlanNoChangeKeepsRowVersion(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	for _, kind := range []string{KindSubscription, KindOneTime} {
		p := publishedPlan(t, ctx, e, publishedPlanOpts{Kind: kind, Reset: &ResetInput{Price: dyuan("2")}})
		res, err := e.svc.SavePlan(ctx, p.ID, saveFrom(p))
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if res.Detail.RowVersion != p.RowVersion || res.Synced != 0 {
			t.Fatalf("%s: 没改也推进了 row_version %d → %d", kind, p.RowVersion, res.Detail.RowVersion)
		}
	}
}

// 已上架套餐一次改名称、价格、用量：各块都写上，用量直接成为新的当前版本（没有草稿）。
func TestSavePlanWritesChangedBlocksAndPublishesUsage(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	p := publishedPlan(t, ctx, e, publishedPlanOpts{})
	oldVer := *p.CurrentVersionID

	in := saveFrom(p)
	in.Name = "改过的名字"
	price := dyuan("12.50")
	in.Tiers = []TierChange{{BillingInterval: IntervalMonth, IntervalCount: 1, UnitAmount: &price}}
	traffic := int64(30 << 30)
	devices := 4
	in.Usage = UsageInput{TrafficBytes: &traffic, MaxDevices: &devices}
	res, err := e.svc.SavePlan(ctx, p.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	d := res.Detail
	if d.Name != "改过的名字" {
		t.Fatalf("name=%s", d.Name)
	}
	if len(d.Prices) == 0 || d.Prices[0].Status != "active" || !d.Prices[0].UnitAmount.Equal(price) {
		t.Fatalf("prices=%+v", d.Prices)
	}
	if d.CurrentVersionID == nil || *d.CurrentVersionID == oldVer || d.DraftVersionID != nil {
		t.Fatalf("用量应直接发布：current=%v draft=%v", d.CurrentVersionID, d.DraftVersionID)
	}
	if d.TrafficBytes == nil || *d.TrafficBytes != traffic || d.MaxDevices == nil || *d.MaxDevices != 4 {
		t.Fatalf("usage=%v %v", d.TrafficBytes, d.MaxDevices)
	}
	// 基本信息、价格、用量、发布各加一
	if d.RowVersion != p.RowVersion+4 {
		t.Fatalf("row_version %d → %d", p.RowVersion, d.RowVersion)
	}
}

// 只改连接数上限也是改用量：发新版本并设为当前，旧版本冻结不变；再存一次不变不发版；清空即发一个不限的版本。
func TestSavePlanMaxConnsPublishesVersion(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	p := publishedPlan(t, ctx, e, publishedPlanOpts{})
	v1 := *p.CurrentVersionID
	conns := func(id uuid.UUID) *int {
		t.Helper()
		vs, err := e.svc.VersionsByIDs(ctx, []uuid.UUID{id})
		if err != nil {
			t.Fatal(err)
		}
		return vs[id].MaxConns
	}

	in := saveFrom(p)
	n := 128
	in.Usage.MaxConns = &n
	res, err := e.svc.SavePlan(ctx, p.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	d := res.Detail
	if d.CurrentVersionID == nil || *d.CurrentVersionID == v1 || d.MaxConns == nil || *d.MaxConns != 128 {
		t.Fatalf("只改连接数上限应发新版本：current=%v conns=%v", d.CurrentVersionID, d.MaxConns)
	}
	v2 := *d.CurrentVersionID
	if got := conns(v2); got == nil || *got != 128 {
		t.Fatalf("新版本的连接数上限 = %v，期望 128", got)
	}
	if got := conns(v1); got != nil {
		t.Fatalf("旧版本冻结，连接数上限应仍为空，得 %v", *got)
	}

	res, err = e.svc.SavePlan(ctx, p.ID, saveFrom(d))
	if err != nil {
		t.Fatal(err)
	}
	if *res.Detail.CurrentVersionID != v2 || res.Detail.RowVersion != d.RowVersion {
		t.Fatalf("用量没变不该发版：current=%v row_version %d → %d", res.Detail.CurrentVersionID, d.RowVersion, res.Detail.RowVersion)
	}

	cleared := saveFrom(res.Detail)
	cleared.Usage.MaxConns = nil
	res, err = e.svc.SavePlan(ctx, p.ID, cleared)
	if err != nil {
		t.Fatal(err)
	}
	if v3 := *res.Detail.CurrentVersionID; v3 == v2 || conns(v3) != nil || res.Detail.MaxConns != nil {
		t.Fatalf("清空连接数上限应发一个不限的版本：current=%v conns=%v", v3, res.Detail.MaxConns)
	}
	if got := conns(v2); got == nil || *got != 128 {
		t.Fatalf("v2 冻结，应仍是 128，得 %v", got)
	}
}

// 没上架的套餐草稿：连接数上限能从 64 清回不限（草稿整份写，不是只写非空字段）。
func TestSavePlanDraftClearsMaxConns(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	p := publishedPlan(t, ctx, e, publishedPlanOpts{Draft: true})
	draftConns := func(d PlanDetail) *int {
		t.Helper()
		if d.CurrentVersionID != nil || d.DraftVersionID == nil {
			t.Fatalf("应仍是没上架的草稿：current=%v draft=%v", d.CurrentVersionID, d.DraftVersionID)
		}
		vs, err := e.svc.VersionsByIDs(ctx, []uuid.UUID{*d.DraftVersionID})
		if err != nil {
			t.Fatal(err)
		}
		return vs[*d.DraftVersionID].MaxConns
	}
	in := saveFrom(p)
	n := 64
	in.Usage.MaxConns = &n
	res, err := e.svc.SavePlan(ctx, p.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if got := draftConns(res.Detail); got == nil || *got != 64 {
		t.Fatalf("草稿的连接数上限 = %v，期望 64", got)
	}
	cleared := saveFrom(res.Detail)
	cleared.Usage.MaxConns = nil
	res, err = e.svc.SavePlan(ctx, p.ID, cleared)
	if err != nil {
		t.Fatal(err)
	}
	if got := draftConns(res.Detail); got != nil {
		t.Fatalf("清空后草稿的连接数上限应为空（不限），得 %d", *got)
	}
}

func TestSavePlanConflictAndRollback(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	p := publishedPlan(t, ctx, e, publishedPlanOpts{})

	stale := saveFrom(p)
	stale.ExpectedRowVersion = p.RowVersion - 1
	stale.Name = "x"
	_, err := e.svc.SavePlan(ctx, p.ID, stale)
	assertRowVersionConflict(t, err)

	// 名称合法、价格非法：整笔 422，名称也不落库
	in := saveFrom(p)
	in.Name = "不该落库"
	bad := dyuan("-1")
	in.Tiers = []TierChange{{BillingInterval: IntervalMonth, IntervalCount: 1, UnitAmount: &bad}}
	_, err = e.svc.SavePlan(ctx, p.ID, in)
	if errCode(err) != errs.ValidationFailed {
		t.Fatalf("期望 422，得到 %v", err)
	}
	if len(errFields(err)) == 0 {
		t.Fatal("fields 为空")
	}
	got, _ := e.svc.GetPlan(ctx, p.ID)
	if got.Name != p.Name || got.RowVersion != p.RowVersion {
		t.Fatalf("应整笔回滚：name=%s rv=%d", got.Name, got.RowVersion)
	}

	// 一次性套餐勾同步：422 update_existing
	one := publishedPlan(t, ctx, e, publishedPlanOpts{Kind: KindOneTime})
	oin := saveFrom(one)
	oin.UpdateExisting = true
	_, err = e.svc.SavePlan(ctx, one.ID, oin)
	if errFields(err)["update_existing"] == "" {
		t.Fatalf("期望 update_existing 字段错，得到 %v", err)
	}
}

// 草稿套餐「保存后上架」：线路检查不过回 422、套餐仍是草稿；过了就上架。
// （用例跑在测试外层事务里，失败那次的写入不会真回滚，所以失败那次不改别的块；整笔回滚由 tx.Manager 保证。）
func TestSavePlanPublishDraftRunsGate(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	p := publishedPlan(t, ctx, e, publishedPlanOpts{Draft: true})

	e.svc.UsePublishGate(fakePublishGate{err: errs.Invalid(map[string]string{"pool_ids": "线路里没有可服务的节点"})})
	in := saveFrom(p)
	in.Publish = true
	if _, err := e.svc.SavePlan(ctx, p.ID, in); errCode(err) != errs.ValidationFailed {
		t.Fatalf("期望线路检查拒绝，得到 %v", err)
	}
	got, _ := e.svc.GetPlan(ctx, p.ID)
	if got.Status != "draft" {
		t.Fatalf("线路检查不过不该上架：status=%s", got.Status)
	}
	in.Name = "上架失败不落库"

	e.svc.UsePublishGate(nil)
	res, err := e.svc.SavePlan(ctx, p.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Detail.Status != "active" || res.Detail.CurrentVersionID == nil || res.Detail.Name != "上架失败不落库" {
		t.Fatalf("应上架：%+v", res.Detail.Plan)
	}

	// 不勾上架、只改用量：草稿套餐仍是草稿，用量写进同一个草稿版本
	d2 := publishedPlan(t, ctx, e, publishedPlanOpts{Draft: true, Name: "仍是草稿"})
	in2 := saveFrom(d2)
	traffic := int64(50 << 30)
	in2.Usage.TrafficBytes = &traffic
	res2, err := e.svc.SavePlan(ctx, d2.ID, in2)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Detail.Status != "draft" || res2.Detail.DraftVersionID == nil || *res2.Detail.DraftVersionID != *d2.DraftVersionID {
		t.Fatalf("草稿套餐不该发布：%+v", res2.Detail.PlanUsage)
	}
}

func TestSavePlanUpdateExistingCallsSync(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)
	sync := &fakeSubSync{n: 3}
	e.svc.UseSubscriptionSync(sync)
	p := publishedPlan(t, ctx, e, publishedPlanOpts{})

	// 不勾：不调
	in := saveFrom(p)
	traffic := int64(40 << 30)
	in.Usage.TrafficBytes = &traffic
	res, err := e.svc.SavePlan(ctx, p.ID, in)
	if err != nil || sync.calls != 0 || res.Synced != 0 {
		t.Fatalf("不勾不该同步：err=%v calls=%d", err, sync.calls)
	}

	// 勾了、没改别的也同步到当前版本
	in = saveFrom(res.Detail)
	in.UpdateExisting = true
	res, err = e.svc.SavePlan(ctx, p.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	if sync.calls != 1 || sync.plan != p.ID || sync.version != *res.Detail.CurrentVersionID || res.Synced != 3 {
		t.Fatalf("sync=%+v synced=%d", sync, res.Synced)
	}
	var n int
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?`, ActionPlanSyncSubscribers, p.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("同步审计条数=%d err=%v", n, err)
	}
	_ = decimal.Zero
}
