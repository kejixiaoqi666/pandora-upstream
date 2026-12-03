package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/money"
)

// lateOrder 建一张新购待付单（30 元套餐、5 元券、余额抵 10，应付 15）并发起支付；返回渠道单号。
func (e *env) lateOrder(t *testing.T, ctx context.Context, code string) (user, planID, orderID uuid.UUID, outTradeNo string) {
	t.Helper()
	user, planID, orderID = e.pendingWithEverything(t, ctx)
	intent, err := e.svc.Pay(asUser(ctx, user), PayInput{OrderID: orderID, Provider: code})
	if err != nil {
		t.Fatal(err)
	}
	return user, planID, orderID, intent.OutTradeNo
}

// at 把订单模块的时钟钉在 t0。
func (e *env) at(t0 time.Time) { e.svc.now = func() time.Time { return t0 } }

// payLate 推一笔易支付成功回调（回执必须是 success）。
func (e *env) payLate(t *testing.T, ctx context.Context, code, ref, outTradeNo string, cents int64) {
	t.Helper()
	ack, err := e.payments.HandleWebhook(ctx, code, epayInbound(ref, outTradeNo, cents))
	if err != nil || !ackOK(ack) {
		t.Fatalf("回调 %s %v", ack.Body, err)
	}
}

// repurchased 读原单挂账案（必须已转入余额）上记的重买订单；没重买回 uuid.Nil。
func (e *env) repurchased(t *testing.T, ctx context.Context, orderID uuid.UUID) uuid.UUID {
	t.Helper()
	var st string
	var rid *uuid.UUID
	if err := e.row(ctx, `SELECT status, repurchase_order_id FROM late_payment_cases WHERE order_id = ?`, orderID).Scan(&st, &rid); err != nil {
		t.Fatal(err)
	}
	if st != "applied" {
		t.Fatalf("挂账案状态 %s，期望已转入余额", st)
	}
	if rid == nil {
		return uuid.Nil
	}
	return *rid
}

// assertNotRepurchased：钱留在余额，没有多出订单、订阅，「已转入余额」通知照发。
func (e *env) assertNotRepurchased(t *testing.T, ctx context.Context, user, orderID uuid.UUID, orders int64) {
	t.Helper()
	if id := e.repurchased(t, ctx, orderID); id != uuid.Nil {
		t.Fatalf("不该重买，得到新单 %s", id)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM orders WHERE user_id = ?`, user); n != orders {
		t.Fatalf("订单 %d 张，期望 %d", n, orders)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND data->>'from_order_id' = ?`,
		ActionLateRepurchased, orderID.String()); n != 0 {
		t.Fatalf("不该写重买审计，得到 %d", n)
	}
	if !e.lateNotified(t, ctx, orderID) {
		t.Fatal("没重买时应照发「已转入余额」通知")
	}
	e.assertNoDrift(t, ctx)
}

// lateNotified 报告原单的挂账案在不在「已转入余额」通知的扫描结果里。
func (e *env) lateNotified(t *testing.T, ctx context.Context, orderID uuid.UUID) bool {
	t.Helper()
	got, err := e.payments.LateAppliedForNotify(ctx, time.Time{}, uuid.Nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range got {
		if c.OrderNo == e.order(t, ctx, orderID).OrderNo {
			return true
		}
	}
	return false
}

// 用户取消后 30 秒付款：按原单（同一张券、同样折扣）新开一张，余额全额付清并开通；只发开通通知。
func TestLateRepurchaseAfterCancel(t *testing.T) {
	e, ctx := newEnv(t)
	code := payCode()
	e.mkPayProvider(t, ctx, code)
	base := time.Now()
	e.at(base)
	user, planID, orderID, otn := e.lateOrder(t, ctx, code)
	if _, err := e.svc.Cancel(asUser(ctx, user), CancelInput{OrderID: orderID}); err != nil {
		t.Fatal(err)
	}
	e.at(base.Add(30 * time.Second))
	e.payLate(t, ctx, code, "pay-"+randHex(8), otn, 1500)

	orig := e.order(t, ctx, orderID)
	if orig.Status != StatusCancelled {
		t.Fatalf("原单 %s", orig.Status)
	}
	newID := e.repurchased(t, ctx, orderID)
	if newID == uuid.Nil {
		t.Fatal("应已重买")
	}
	n := e.order(t, ctx, newID)
	if n.Status != StatusFulfilled || n.Kind != KindNew || n.OrderNo == orig.OrderNo {
		t.Fatalf("新单 %s %s %s", n.Status, n.Kind, n.OrderNo)
	}
	if !sameCoupon(n.CouponID, orig.CouponID) {
		t.Fatal("新单应套同一张券")
	}
	mustEq(t, "小计", n.SubtotalAmount, dec("30"))
	mustEq(t, "折扣", n.DiscountAmount, dec("5"))
	mustEq(t, "总额", n.TotalAmount, dec("25"))
	mustEq(t, "余额付", n.BalanceApplied, dec("25"))
	mustEq(t, "应付", n.PayableAmount, dec("0"))
	if st := e.strCol(t, ctx, `SELECT status FROM coupon_redemptions WHERE order_id = ?`, newID); st != "captured" {
		t.Fatalf("新单的券 %s", st)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM subscriptions WHERE source_order_id = ? AND plan_id = ?`, newID, planID); n != 1 {
		t.Fatalf("新单应开出 1 份，得到 %d", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM subscriptions WHERE source_order_id = ?`, orderID); n != 0 {
		t.Fatalf("原单不该开通，得到 %d", n)
	}
	// 取消退回 10 + 迟到 15 = 25，全部用在新单上
	mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("0"))
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ? AND data->>'from_order_no' = ?`,
		ActionLateRepurchased, newID, orig.OrderNo); n != 1 {
		t.Fatalf("重买审计 %d 条", n)
	}
	if e.lateNotified(t, ctx, orderID) {
		t.Fatal("重买了就不该再发「已转入余额」通知")
	}
	paid, err := e.svc.PaidForNotify(ctx, time.Time{}, uuid.Nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range paid {
		found = found || p.OrderID == newID
	}
	if !found {
		t.Fatal("新单应进开通通知的扫描")
	}
	e.assertNoDrift(t, ctx)

	// 同一回调再到：按渠道流水号去重，不再买第二张
	e.payLate(t, ctx, code, e.strCol(t, ctx, `SELECT provider_payment_id FROM payments WHERE order_id = ?`, orderID), otn, 1500)
	if n := e.count(t, ctx, `SELECT count(*) FROM orders WHERE user_id = ?`, user); n != 2 {
		t.Fatalf("重复回调后订单 %d 张，期望 2", n)
	}
	e.assertNoDrift(t, ctx)
}

// 超时关单：59 秒内到的款重买，61 秒到的只转余额。
func TestLateRepurchaseExpiryWindow(t *testing.T) {
	for _, tc := range []struct {
		after time.Duration
		want  bool
	}{{59 * time.Second, true}, {61 * time.Second, false}} {
		t.Run(tc.after.String(), func(t *testing.T) {
			e, ctx := newEnv(t)
			code := payCode()
			e.mkPayProvider(t, ctx, code)
			base := time.Now()
			e.at(base)
			user, _, orderID, otn := e.lateOrder(t, ctx, code)
			expiredAt := base.Add(PaymentWindow + time.Second)
			e.at(expiredAt)
			if _, err := e.svc.ExpireDue(ctx, 10); err != nil {
				t.Fatal(err)
			}
			if st := e.order(t, ctx, orderID).Status; st != StatusExpired {
				t.Fatalf("前置：订单 %s", st)
			}
			e.at(expiredAt.Add(tc.after))
			e.payLate(t, ctx, code, "pay-"+randHex(8), otn, 1500)
			if got := e.repurchased(t, ctx, orderID) != uuid.Nil; got != tc.want {
				t.Fatalf("超时后 %s 到款：重买 %v，期望 %v", tc.after, got, tc.want)
			}
			if !tc.want {
				e.assertNotRepurchased(t, ctx, user, orderID, 1)
				mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("25"))
			}
			e.assertNoDrift(t, ctx)
		})
	}
}

// 不重买的几种情形：管理员取消、券停用、原单之后又下了同款、余额被花掉、套餐停售。钱都留在余额。
func TestLateRepurchaseSkipped(t *testing.T) {
	cases := []struct {
		name string
		// prep 在取消之后、到款之前做；返回这时用户名下应有的订单数
		prep  func(t *testing.T, e *env, ctx context.Context, user, planID uuid.UUID) int64
		admin bool
		// balance 是到款后的余额（分）
		balance int64
	}{
		{name: "管理员取消", admin: true, balance: 2500,
			prep: func(*testing.T, *env, context.Context, uuid.UUID, uuid.UUID) int64 { return 1 }},
		{name: "券停用", balance: 2500, prep: func(t *testing.T, e *env, ctx context.Context, user, _ uuid.UUID) int64 {
			e.mustExec(t, ctx, `UPDATE coupons SET status = 'paused' WHERE id = (SELECT coupon_id FROM orders WHERE user_id = ?)`, user)
			return 1
		}},
		{name: "又买了同款", balance: 2500, prep: func(t *testing.T, e *env, ctx context.Context, user, planID uuid.UUID) int64 {
			// 已开通的同款单：待付单检查拦不住，只有「原单之后又下过同款」那条查重能拦
			priceID := e.strCol(t, ctx, `SELECT price_id::text FROM order_items oi JOIN orders o ON o.id = oi.order_id WHERE o.user_id = ?`, user)
			e.giveBalance(t, ctx, user, 3000)
			if c := e.buyNew(t, ctx, user, planID, uuid.MustParse(priceID), Checkout{UseBalance: dec("30")}); c.Status != StatusFulfilled {
				t.Fatalf("前置：余额买同款 %s", c.Status)
			}
			return 2
		}},
		{name: "余额被花掉", balance: 1500, prep: func(t *testing.T, e *env, ctx context.Context, user, _ uuid.UUID) int64 {
			other, _, otherPrice := e.mkPlan(t, ctx, 1000, "month")
			if c := e.buyNew(t, ctx, user, other, otherPrice, Checkout{UseBalance: dec("10")}); c.Status != StatusFulfilled {
				t.Fatalf("前置：余额买别的套餐 %s", c.Status)
			}
			return 2
		}},
		{name: "套餐停售", balance: 2500, prep: func(t *testing.T, e *env, ctx context.Context, _, planID uuid.UUID) int64 {
			e.mustExec(t, ctx, `UPDATE plans SET allow_new_purchase = false WHERE id = ?`, planID)
			return 1
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx := newEnv(t)
			code := payCode()
			e.mkPayProvider(t, ctx, code)
			base := time.Now()
			e.at(base)
			user, planID, orderID, otn := e.lateOrder(t, ctx, code)
			in := CancelInput{OrderID: orderID}
			cctx := asUser(ctx, user)
			if tc.admin {
				v := e.order(t, ctx, orderID).StateVersion
				in = CancelInput{OrderID: orderID, Admin: true, ExpectedStateVersion: &v}
				cctx = asAdmin(ctx, e.mkUser(t, ctx))
			}
			if _, err := e.svc.Cancel(cctx, in); err != nil {
				t.Fatal(err)
			}
			orders := tc.prep(t, e, ctx, user, planID)
			e.at(base.Add(20 * time.Second))
			e.payLate(t, ctx, code, "pay-"+randHex(8), otn, 1500)
			e.assertNotRepurchased(t, ctx, user, orderID, orders)
			mustEq(t, "余额", e.balanceOf(t, ctx, user), money.FromCents(tc.balance))
		})
	}
}

// 续费单取消后 10 秒付款：按原价格档再续一张，余额付清并开通。
func TestLateRepurchaseRenewal(t *testing.T) {
	e, ctx := newEnv(t)
	code := payCode()
	e.mkPayProvider(t, ctx, code)
	base := time.Now()
	e.at(base)
	user := e.mkUser(t, ctx)
	planID, versionID, priceID := e.mkPlan(t, ctx, 2000, "month")
	sub := e.provision(t, ctx, user, planID, versionID, priceID, 2000)
	r, err := e.svc.CreateRenewalOrder(asUser(ctx, user), RenewalOrderInput{SubscriptionID: sub.ID})
	if err != nil {
		t.Fatal(err)
	}
	intent, err := e.svc.Pay(asUser(ctx, user), PayInput{OrderID: r.OrderID, Provider: code})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Cancel(asUser(ctx, user), CancelInput{OrderID: r.OrderID}); err != nil {
		t.Fatal(err)
	}
	e.at(base.Add(10 * time.Second))
	e.payLate(t, ctx, code, "pay-"+randHex(8), intent.OutTradeNo, 2000)

	newID := e.repurchased(t, ctx, r.OrderID)
	if newID == uuid.Nil {
		t.Fatal("续费单应已重买")
	}
	n := e.order(t, ctx, newID)
	if n.Status != StatusFulfilled || n.Kind != KindRenewal || n.SubscriptionID == nil || *n.SubscriptionID != sub.ID {
		t.Fatalf("新单 %s %s %v", n.Status, n.Kind, n.SubscriptionID)
	}
	mustEq(t, "余额付", n.BalanceApplied, dec("20"))
	mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("0"))
	e.assertNoDrift(t, ctx)
}

// 新单已建好、已开通，最后一步「记到挂账案上」失败：整段重买撤掉——没有新单、没有订阅、没有开通通知、
// 券没被再用一次，钱留在余额，照发「已转入余额」。触发器在记案那条 UPDATE 上报错（用例结束随事务回滚）。
func TestLateRepurchaseFailsAfterPlacing(t *testing.T) {
	e, ctx := newEnv(t)
	code := payCode()
	e.mkPayProvider(t, ctx, code)
	base := time.Now()
	e.at(base)
	user, _, orderID, otn := e.lateOrder(t, ctx, code)
	if _, err := e.svc.Cancel(asUser(ctx, user), CancelInput{OrderID: orderID}); err != nil {
		t.Fatal(err)
	}
	e.mustExec(t, ctx, `CREATE FUNCTION test_reject_repurchase_mark() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'test: 记案失败'; END $$`)
	e.mustExec(t, ctx, `CREATE TRIGGER test_reject_repurchase_mark BEFORE UPDATE OF repurchase_order_id ON late_payment_cases
FOR EACH ROW WHEN (NEW.repurchase_order_id IS NOT NULL) EXECUTE FUNCTION test_reject_repurchase_mark()`)
	e.at(base.Add(30 * time.Second))
	e.payLate(t, ctx, code, "pay-"+randHex(8), otn, 1500)

	e.assertNotRepurchased(t, ctx, user, orderID, 1)
	mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("25"))
	if n := e.count(t, ctx, `SELECT count(*) FROM subscriptions WHERE user_id = ?`, user); n != 0 {
		t.Fatalf("不该开出订阅，得到 %d", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM coupon_redemptions r JOIN orders o ON o.id = r.order_id WHERE o.user_id = ?`, user); n != 1 {
		t.Fatalf("券的占用记录 %d 条，期望只有原单那 1 条", n)
	}
	// 只数这张原单的重买：测试库是各包共用的，别的包同时在跑的用例也会提交重买的建单审计
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND data->>'late_repurchase_of' = ?`, ActionOrderCreated, e.order(t, ctx, orderID).OrderNo); n != 0 {
		t.Fatalf("不该留下重买的建单审计，得到 %d", n)
	}
	paid, err := e.svc.PaidForNotify(ctx, time.Time{}, uuid.Nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paid {
		if p.UserID == user {
			t.Fatal("不该进开通通知的扫描")
		}
	}
}
