package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

// addBoost 给套餐配一档流量加油包。
func (e *env) addBoost(t *testing.T, ctx context.Context, planID uuid.UUID, bytes, cents int64) {
	t.Helper()
	e.mustExec(t, ctx, `INSERT INTO plan_boosts (plan_id, traffic_bytes, price) VALUES (?, ?, ?)`, planID, bytes, money.FromCents(cents))
}

// bonusTraffic 读 cycle 流量行的 bonus_value。
func (e *env) bonusTraffic(t *testing.T, ctx context.Context, subID uuid.UUID) int64 {
	t.Helper()
	return e.count(t, ctx, `SELECT bonus_value FROM quota_balances WHERE subscription_id = ? AND metric = 'traffic.bytes' AND period = 'cycle'`, subID)
}

// TestBoostQuote 没配档位报价空；配了每档一条；指定一档只报那一档；不存在的档位 conflict。
func TestBoostQuote(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	sub, planID, _, _ := e.liveSub(t, ctx, user, 3000)

	res, err := e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteBoost, SubscriptionID: &sub.ID})
	if err != nil || len(res.Quotes) != 0 {
		t.Fatalf("没配档位应空，得到 %+v %v", res, err)
	}

	e.addBoost(t, ctx, planID, 10*gib, 500)
	e.addBoost(t, ctx, planID, 50*gib, 2000)
	res, err = e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteBoost, SubscriptionID: &sub.ID})
	if err != nil || len(res.Quotes) != 2 {
		t.Fatalf("应两档，得到 %+v %v", res, err)
	}
	mustEq(t, "第一档", res.Quotes[0].Total, dec("5"))
	if res.Quotes[0].BoostBytes == nil || *res.Quotes[0].BoostBytes != 10*gib {
		t.Fatalf("BoostBytes %v", res.Quotes[0].BoostBytes)
	}

	one := 50 * gib
	res, err = e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteBoost, SubscriptionID: &sub.ID, BoostBytes: &one})
	if err != nil || len(res.Quotes) != 1 {
		t.Fatalf("指定一档 %+v %v", res, err)
	}
	mustEq(t, "50G 档", res.Quotes[0].Total, dec("20"))

	bad := 7 * gib
	if _, err = e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteBoost, SubscriptionID: &sub.ID, BoostBytes: &bad}); codeOf(err) != errs.Conflict {
		t.Fatalf("不存在的档位应 conflict，得到 %v", err)
	}
}

// TestBoostPaidAddsBonus 付清后履约：流量加到本期 bonus_value，订单行带快照流量，账不漂。
func TestBoostPaidAddsBonus(t *testing.T) {
	e, ctx := newEnv(t)
	code := payCode()
	e.mkPayProvider(t, ctx, code)
	user := e.mkUser(t, ctx)
	sub, planID, _, _ := e.liveSub(t, ctx, user, 3000)
	e.addBoost(t, ctx, planID, 10*gib, 500)

	c, err := e.svc.CreateBoostOrder(asUser(ctx, user), BoostOrderInput{SubscriptionID: sub.ID, BoostBytes: 10 * gib})
	if err != nil || c.Status != StatusPending {
		t.Fatalf("建单 %+v %v", c, err)
	}
	// 买之后改价不影响这一单：订单行快照了金额与流量
	e.mustExec(t, ctx, `UPDATE plan_boosts SET price = ? WHERE plan_id = ?`, money.FromCents(900), planID)
	e.payAndNotify(t, ctx, user, c.OrderID, code, "bst-"+randHex(8))

	if o := e.order(t, ctx, c.OrderID); o.Status != StatusFulfilled {
		t.Fatalf("订单 %s", o.Status)
	}
	if got := e.bonusTraffic(t, ctx, sub.ID); got != 10*gib {
		t.Fatalf("bonus_value = %d，应为 %d", got, 10*gib)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM order_items WHERE order_id = ? AND price_id IS NULL AND boost_bytes = ? AND snapshot_name LIKE '流量加油包 · %' AND unit_amount = 5`, c.OrderID, 10*gib); n != 1 {
		t.Fatalf("订单行形状 %d", n)
	}
	// 收入构成里加油包单列一类（金额取订单实付，不受买后改价影响）
	sb, err := e.svc.SalesBreakdown(ctx, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var boostSales *KindSales
	for i := range sb.Kinds {
		if sb.Kinds[i].Kind == string(KindBoost) {
			boostSales = &sb.Kinds[i]
		}
	}
	if boostSales == nil || boostSales.Orders < 1 || boostSales.Amount.IsZero() {
		t.Fatalf("收入构成缺加油包: %+v", sb.Kinds)
	}
	e.assertNoDrift(t, ctx)
}

// TestBoostZeroPayWithBalance 余额全额当场履约。
func TestBoostZeroPayWithBalance(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	sub, planID, _, _ := e.liveSub(t, ctx, user, 3000)
	e.addBoost(t, ctx, planID, 10*gib, 500)
	e.giveBalance(t, ctx, user, 500)

	c, err := e.svc.CreateBoostOrder(asUser(ctx, user), BoostOrderInput{
		SubscriptionID: sub.ID,
		BoostBytes:     10 * gib,
		Checkout:       Checkout{UseBalance: dec("5")},
	})
	if err != nil || c.Status != StatusFulfilled {
		t.Fatalf("建单 %+v %v", c, err)
	}
	if got := e.bonusTraffic(t, ctx, sub.ID); got != 10*gib {
		t.Fatalf("bonus_value = %d", got)
	}
	mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("0"))
	e.assertNoDrift(t, ctx)
}

// TestBoostPendingConflictAndNotSold 有待付单时报价与建单 order_pending；没配这一档建单 conflict。
func TestBoostPendingConflictAndNotSold(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	sub, planID, _, _ := e.liveSub(t, ctx, user, 3000)
	e.addBoost(t, ctx, planID, 10*gib, 500)

	if _, err := e.svc.CreateBoostOrder(asUser(ctx, user), BoostOrderInput{SubscriptionID: sub.ID, BoostBytes: 99 * gib}); codeOf(err) != errs.Conflict {
		t.Fatalf("没这一档应 conflict，得到 %v", err)
	}
	first, err := e.svc.CreateBoostOrder(asUser(ctx, user), BoostOrderInput{SubscriptionID: sub.ID, BoostBytes: 10 * gib})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteBoost, SubscriptionID: &sub.ID}); codeOf(err) != errs.OrderPending {
		t.Fatalf("报价应 order_pending，得到 %v", err)
	}
	_, err = e.svc.CreateBoostOrder(asUser(ctx, user), BoostOrderInput{SubscriptionID: sub.ID, BoostBytes: 10 * gib})
	ee := errs.As(err)
	if ee.Code != errs.OrderPending || ee.Fields["order_id"] != first.OrderID.String() {
		t.Fatalf("建单应 order_pending 带 order_id，得到 %v", err)
	}
}

// TestBoostRejectsCoupon 加油包不收券：建单带券码被拒，报价落 coupon_error。
func TestBoostRejectsCoupon(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	sub, planID, _, _ := e.liveSub(t, ctx, user, 3000)
	e.addBoost(t, ctx, planID, 10*gib, 500)
	open := couponCode()
	e.mkCoupon(t, ctx, open, 100)

	res, err := e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteBoost, SubscriptionID: &sub.ID, CouponCode: open})
	if err != nil || len(res.Quotes) != 1 || res.Quotes[0].CouponError == nil {
		t.Fatalf("报价应带 coupon_error，得到 %+v %v", res, err)
	}
	mustEq(t, "原价", res.Quotes[0].Total, dec("5"))
	_, err = e.svc.CreateBoostOrder(asUser(ctx, user), BoostOrderInput{
		SubscriptionID: sub.ID, BoostBytes: 10 * gib, Checkout: Checkout{CouponCode: open},
	})
	if codeOf(err) != errs.ValidationFailed {
		t.Fatalf("带券建单应 validation_failed，得到 %v", err)
	}
}

// TestBoostNotLiveAndOneTime 过期的订阅报价空、建单 validation_failed；一次性套餐不卖。
func TestBoostNotLiveAndOneTime(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	sub, planID, _, _ := e.liveSub(t, ctx, user, 3000)
	e.addBoost(t, ctx, planID, 10*gib, 500)
	e.lapseSub(t, ctx, sub.ID)

	res, err := e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteBoost, SubscriptionID: &sub.ID})
	if err != nil || len(res.Quotes) != 0 {
		t.Fatalf("过期报价应空，得到 %+v %v", res, err)
	}
	if _, err = e.svc.CreateBoostOrder(asUser(ctx, user), BoostOrderInput{SubscriptionID: sub.ID, BoostBytes: 10 * gib}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("建单应 validation_failed，得到 %v", err)
	}

	// 一次性套餐：库里放得下档位行，但服务按套餐类型拒卖（目录层的校验另有用例）
	otPlan, otVer, otPrice := e.mkOneTimePlan(t, ctx, 1000, 100*gib, nil)
	otSub := e.provision(t, ctx, user, otPlan, otVer, otPrice, 1000)
	e.addBoost(t, ctx, otPlan, 10*gib, 500)
	res, err = e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteBoost, SubscriptionID: &otSub.ID})
	if err != nil || len(res.Quotes) != 0 {
		t.Fatalf("一次性套餐应空，得到 %+v %v", res, err)
	}
}

// TestBoostLateAfterExpiry 待付单支付前订阅过期，回调进挂账 ineligible_subscription，流量不变。
func TestBoostLateAfterExpiry(t *testing.T) {
	e, ctx := newEnv(t)
	code := payCode()
	e.mkPayProvider(t, ctx, code)
	user := e.mkUser(t, ctx)
	sub, planID, _, _ := e.liveSub(t, ctx, user, 3000)
	e.addBoost(t, ctx, planID, 10*gib, 500)

	c, err := e.svc.CreateBoostOrder(asUser(ctx, user), BoostOrderInput{SubscriptionID: sub.ID, BoostBytes: 10 * gib})
	if err != nil {
		t.Fatal(err)
	}
	intent, err := e.svc.Pay(asUser(ctx, user), PayInput{OrderID: c.OrderID, Provider: code})
	if err != nil {
		t.Fatal(err)
	}
	e.lapseSub(t, ctx, sub.ID)

	ack, err := e.payments.HandleWebhook(ctx, code, epayInbound("pay-"+randHex(8), intent.OutTradeNo, 500))
	if err != nil || !ackOK(ack) {
		t.Fatalf("回调 %s %v", ack.Body, err)
	}
	kind, ostatus, _ := e.lateCase(t, ctx, c.OrderID)
	if kind != "ineligible_subscription" || ostatus != StatusPending {
		t.Fatalf("挂账 kind=%q order_status=%q", kind, ostatus)
	}
	if e.bonusTraffic(t, ctx, sub.ID) != 0 {
		t.Fatal("bonus_value 不应变")
	}
	e.assertNoDrift(t, ctx)
}

// TestBoostBonusLandsOnCycleRow 买到的流量落在会被周期滚动清零的 bonus_value 列（与礼品卡、后台加流量同口径）。
func TestBoostBonusLandsOnCycleRow(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	sub, planID, _, _ := e.liveSub(t, ctx, user, 3000)
	e.addBoost(t, ctx, planID, 10*gib, 500)
	e.giveBalance(t, ctx, user, 500)
	if _, err := e.svc.CreateBoostOrder(asUser(ctx, user), BoostOrderInput{
		SubscriptionID: sub.ID, BoostBytes: 10 * gib, Checkout: Checkout{UseBalance: dec("5")},
	}); err != nil {
		t.Fatal(err)
	}
	if e.bonusTraffic(t, ctx, sub.ID) != 10*gib {
		t.Fatal("买到的流量应已加上")
	}
	// 滚动清零的实现在 subscription（Go 清 bonus_value）；这里只确认买到的量落在会被它清的那一列
	if n := e.count(t, ctx, `SELECT count(*) FROM quota_balances WHERE subscription_id = ? AND metric = 'traffic.bytes' AND period = 'cycle' AND bonus_value > 0`, sub.ID); n != 1 {
		t.Fatalf("应落在 cycle 行的 bonus_value，得到 %d 行", n)
	}
}
