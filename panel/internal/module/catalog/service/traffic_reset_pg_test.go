package service

// 订阅套餐的流量重置方式（plans.traffic_reset）：建好后不可改，版本的流量配额周期跟着它走。

import (
	"testing"

	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

func yearTier() []TierInput {
	return []TierInput{{BillingInterval: IntervalYear, IntervalCount: 1, UnitAmount: decimal.RequireFromString("99.00")}}
}

func monthResetCreate(name string, reset string) PlanCreate {
	return PlanCreate{
		Kind:         KindSubscription,
		TrafficReset: reset,
		Name:         name,
		Tiers:        yearTier(),
		Usage:        UsageInput{TrafficBytes: int64Ptr(100 << 30)},
		Sales:        SalesInput{Visibility: VisibilityPublic, AllowNewPurchase: true, AllowRenewal: true, AllowUpgrade: true},
	}
}

// TestCreatePlanTrafficReset 年付套餐选每月重置：套餐记 month、草稿版本的流量配额落 month 周期；缺省记 cycle、落 cycle；
// 之后改用量写的新草稿仍是 month 周期。
func TestCreatePlanTrafficReset(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)

	monthly, err := e.svc.CreatePlan(ctx, monthResetCreate("年付按月给流量", TrafficResetMonth))
	if err != nil {
		t.Fatal(err)
	}
	if monthly.TrafficReset != TrafficResetMonth {
		t.Fatalf("套餐应记每月重置：%q", monthly.TrafficReset)
	}
	q := monthly.Versions[0].Quotas
	if len(q) != 1 || q[0].Period != PeriodMonth || q[0].Limit == nil || *q[0].Limit != 100<<30 {
		t.Fatalf("流量配额应落 month 周期：%+v", q)
	}

	def, err := e.svc.CreatePlan(ctx, monthResetCreate("缺省按周期", ""))
	if err != nil {
		t.Fatal(err)
	}
	if def.TrafficReset != TrafficResetCycle || def.Versions[0].Quotas[0].Period != PeriodCycle {
		t.Fatalf("缺省应是 cycle：%q %+v", def.TrafficReset, def.Versions[0].Quotas)
	}

	after, err := e.svc.UpdateUsage(ctx, monthly.ID, UsageUpdate{
		ExpectedRowVersion: monthly.RowVersion,
		Usage:              UsageInput{TrafficBytes: int64Ptr(150 << 30)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if after.TrafficReset != TrafficResetMonth {
		t.Fatalf("改用量不应改重置方式：%q", after.TrafficReset)
	}
	var draft *Version
	for i := range after.Versions {
		if after.DraftVersionID != nil && after.Versions[i].ID == *after.DraftVersionID {
			draft = &after.Versions[i]
		}
	}
	if draft == nil || len(draft.Quotas) != 1 || draft.Quotas[0].Period != PeriodMonth || *draft.Quotas[0].Limit != 150<<30 {
		t.Fatalf("新草稿的流量配额仍应是 month 周期：%+v", draft)
	}
}

func TestCreatePlanTrafficResetValidation(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)

	oneTime := PlanCreate{
		Kind:         KindOneTime,
		TrafficReset: TrafficResetMonth,
		Name:         "一次性按月",
		OneTime:      &OneTimeInput{UnitAmount: decimal.RequireFromString("9.90")},
		Usage:        UsageInput{TrafficBytes: int64Ptr(1 << 30)},
		Sales:        SalesInput{Visibility: VisibilityPublic, AllowNewPurchase: true},
	}
	if _, err := e.svc.CreatePlan(ctx, oneTime); errCode(err) != errs.ValidationFailed || errFields(err)["traffic_reset"] == "" {
		t.Fatalf("一次性套餐不能按月重置：%v %v", err, errFields(err))
	}
	if _, err := e.svc.CreatePlan(ctx, monthResetCreate("乱填", "year")); errCode(err) != errs.ValidationFailed || errFields(err)["traffic_reset"] == "" {
		t.Fatalf("未知重置方式：%v %v", err, errFields(err))
	}
}

// TestTrafficResetFrozenByDB 库里兜底：重置方式一经建好不能改；一次性套餐也写不进 month；写同值不算改。
func TestTrafficResetFrozenByDB(t *testing.T) {
	e, ctx := newEnv(t)
	ctx, _ = seedAdmin(t, ctx, e)

	monthly, err := e.svc.CreatePlan(ctx, monthResetCreate("冻结的月重置", TrafficResetMonth))
	if err != nil {
		t.Fatal(err)
	}
	err = execSavepoint(t, ctx, e, "tr_frozen", `UPDATE plans SET traffic_reset = 'cycle' WHERE id = ?`, monthly.ID)
	assertRestrictViolation(t, err)
	if err := execSavepoint(t, ctx, e, "tr_same", `UPDATE plans SET traffic_reset = 'month', name = name WHERE id = ?`, monthly.ID); err != nil {
		t.Fatalf("写同值不应被拒：%v", err)
	}

	err = execSavepoint(t, ctx, e, "tr_onetime", `INSERT INTO plans (code, name, kind, traffic_reset, allow_renewal) VALUES (?, '库里一次性按月', 'one_time', 'month', false)`,
		uniqCode(t, "ot"))
	if code := testkit.SQLState(err); code != "23514" {
		t.Fatalf("一次性套餐写 month 应撞 CHECK（23514），得 %q：%v", code, err)
	}
}
