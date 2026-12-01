package service

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

// softDeletePlan 与 catalog repo.SoftDeletePlan 同样的写法。
func (e *env) softDeletePlan(t *testing.T, ctx context.Context, planID uuid.UUID) {
	t.Helper()
	e.mustExec(t, ctx, `UPDATE plans SET deleted_at = now(), visibility = 'hidden', recommended = false,
		allow_new_purchase = false, allow_renewal = false, allow_upgrade = false, row_version = row_version + 1 WHERE id = ?`, planID)
}

// 删套餐前下的待付新购单（PR #79 审查应改 4）：删除后不能再发起付款；删除前已建好的付款意图到账，走商品停售那条路：
// 订单关成 cancelled（plan_archived）、钱转进余额，不开订阅。修之前删除后照样能付款、回调后开出了一份。
func TestPendingOrderOnDeletedPlanPG(t *testing.T) {
	e, ctx := newEnv(t)
	e.mkPayProvider(t, ctx, "epay-ns")
	u := e.mkUser(t, ctx)
	planID, _, priceID := e.mkPlan(t, ctx, 3000, "month")
	early := e.buyNew(t, ctx, u, planID, priceID, Checkout{})
	intent, err := e.svc.Pay(asUser(ctx, u), PayInput{OrderID: early.OrderID, Provider: "epay-ns"})
	if err != nil {
		t.Fatal(err)
	}
	late := e.buyNew(t, ctx, e.mkUser(t, ctx), planID, priceID, Checkout{})
	e.softDeletePlan(t, ctx, planID)

	if _, err := e.svc.Pay(asUser(ctx, e.order(t, ctx, late.OrderID).UserID), PayInput{OrderID: late.OrderID, Provider: "epay-ns"}); codeOf(err) != errs.OrderLapsed {
		t.Fatalf("已删除套餐的待付单不该再能发起付款，得 %v", err)
	}

	before := e.balanceOf(t, ctx, u)
	amt, _ := money.ToCents(intent.Amount)
	ack, err := e.payments.HandleWebhook(ctx, "epay-ns", epayInbound("plan-del", intent.OutTradeNo, amt))
	if err != nil || !ackOK(ack) {
		t.Fatalf("回调：%v %v", ack, err)
	}
	o := e.order(t, ctx, early.OrderID)
	if o.Status != StatusCancelled || o.CancelReason == nil || *o.CancelReason != ReasonPlanArchived {
		t.Fatalf("订单应关成 cancelled / plan_archived，得 %s %v", o.Status, o.CancelReason)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM subscriptions WHERE user_id = ? AND plan_id = ?`, u, planID); n != 0 {
		t.Fatalf("已删除的套餐开出了 %d 份订阅", n)
	}
	mustEq(t, "实付转进余额", e.balanceOf(t, ctx, u).Sub(before), intent.Amount)
}
