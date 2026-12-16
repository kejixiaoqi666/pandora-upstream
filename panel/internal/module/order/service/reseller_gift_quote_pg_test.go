package service

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
)

func TestGiftQuoteRepricePG(t *testing.T) {
	e, ctx := newEnv(t)
	owner := e.mkUser(t, ctx)
	plan, _, old := e.mkPlan(t, ctx, 3000, "month")
	other, _, _ := e.mkPlan(t, ctx, 500, "month")
	q, err := e.svc.GiftQuote(ctx, owner, plan, old, 2000, false)
	if err != nil || q.PriceID != old || q.PlanName == "" || q.Permanent || q.TrafficLimit == nil || *q.TrafficLimit != 100*gib {
		t.Fatalf("开卡报价 %+v, err=%v", q, err)
	}
	mustEq(t, "开卡报价", q.UnitPrice, dec("24.00"))
	e.mustExec(t, ctx, `INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count)
		VALUES (?, 'subscription', 70, 'month', 3), (?, 'subscription', 230, 'year', 1)`, plan, plan)
	e.mustExec(t, ctx, `UPDATE prices SET status = 'archived', row_version = row_version + 1 WHERE id = ?`, old)
	if _, err := e.svc.GiftQuote(ctx, owner, plan, old, 1500, true); !errors.Is(err, catalogsvc.ErrPriceArchived) {
		t.Fatalf("月价已撤，不能换成季价或年价: %v", err)
	}
	var fresh uuid.UUID
	if err := e.row(ctx, `INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count)
		VALUES (?, 'subscription', 9.99, 'month', 1) RETURNING id`, plan).Scan(&fresh); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.GiftQuote(ctx, owner, plan, old, 1500, false); !errors.Is(err, catalogsvc.ErrPriceArchived) {
		t.Fatalf("开卡不能替换旧价: %v", err)
	}
	if _, err := e.svc.GiftQuote(ctx, owner, other, old, 1500, true); !errors.Is(err, catalogsvc.ErrNotFound) {
		t.Fatalf("不能跨套餐: %v", err)
	}
	q, err = e.svc.GiftQuote(ctx, owner, plan, old, 1500, true)
	if err != nil || q.PriceID != fresh {
		t.Fatalf("兑换报价 %+v, err=%v", q, err)
	}
	mustEq(t, "新价与新折扣", q.UnitPrice, dec("8.49"))
	mustEq(t, "报价不扣款", e.balanceOf(t, ctx, owner), dec("0"))
	e.mustExec(t, ctx, `UPDATE plans SET allow_new_purchase = false, row_version = row_version + 1 WHERE id = ?`, plan)
	if _, err := e.svc.GiftQuote(ctx, owner, plan, old, 1500, true); !errors.Is(err, catalogsvc.ErrNewPurchaseClosed) {
		t.Fatalf("关闭新购后不能兑换: %v", err)
	}
}

func TestGiftQuoteOneTimePG(t *testing.T) {
	e, ctx := newEnv(t)
	owner := e.mkUser(t, ctx)
	plan, _, old := e.mkOneTimePlan(t, ctx, 1, 7*gib, nil)
	q, err := e.svc.GiftQuote(ctx, owner, plan, old, 2000, true)
	if err != nil || !q.Permanent || q.PriceID != old {
		t.Fatalf("永久卡报价 %+v, err=%v", q, err)
	}
	mustEq(t, "折后不足一分仍有报价", q.UnitPrice, dec("0"))
	e.mustExec(t, ctx, `UPDATE prices SET status = 'archived', row_version = row_version + 1 WHERE id = ?`, old)
	e.mustExec(t, ctx, `INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count, validity_days)
		VALUES (?, 'one_time', 50, 'one_time', 1, 30)`, plan)
	if _, err := e.svc.GiftQuote(ctx, owner, plan, old, 2000, true); !errors.Is(err, catalogsvc.ErrPriceArchived) {
		t.Fatalf("永久不能换成 30 天: %v", err)
	}
}
