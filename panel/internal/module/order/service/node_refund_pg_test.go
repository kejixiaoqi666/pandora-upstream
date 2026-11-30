package service

// 单买节点付了款却没开通（待拍板第 65 项）：下单后、付款前，买家这个节点的授权被后台改成长期有效，ApplyNodePurchase 什么也不做。
// 这单要自动退回余额（走账本、同一单只退一次，回调重放与并发结算都只退一次），再记一条告警。

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// spyAlerts 记下告警中心收到的告警。
type spyAlerts struct {
	mu  sync.Mutex
	got []paymentsvc.Alert
}

func (s *spyAlerts) RaisePaymentAlert(_ context.Context, a paymentsvc.Alert) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, a)
	return nil
}

// nodeRefundFixture 建一个在卖的节点商品（月付 10 元），返回节点与价格。
func nodeRefundFixture(t *testing.T, e *env, ctx context.Context) (node, price, planID, versionID, planPrice uuid.UUID) {
	t.Helper()
	cat := nodeShopEnv(t, e)
	node = e.mkNode(t, ctx, "退款专线")
	e.mustExec(t, ctx, `UPDATE nodes SET allow_standalone_sale = true WHERE id = ?`, node)
	planID, versionID, planPrice = e.mkPlan(t, ctx, 3000, "month")
	prod, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{
		PlanID: planID, NodeID: node, Name: "退款专线", AllowNew: true, AllowRenewal: true,
		Prices: []catalogsvc.NodePriceInput{{Interval: "month", IntervalCount: 1, Amount: dec("10")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return node, prod.Prices[0].ID, planID, versionID, planPrice
}

// pendingRenewalThenLongTerm：买家持有这个节点 3 天后到期的授权，下一张续费单（待付），然后管理员把授权改成长期有效。
func pendingRenewalThenLongTerm(t *testing.T, e *env, ctx context.Context, node, price, planID, versionID, planPrice uuid.UUID, longTerm bool) (user, orderID uuid.UUID) {
	t.Helper()
	return pendingRenewalWithBalance(t, e, ctx, node, price, planID, versionID, planPrice, longTerm, 0)
}

// pendingRenewalWithBalance 同上，买家先有 balanceCents 分余额，下单时全部用来抵扣。
func pendingRenewalWithBalance(t *testing.T, e *env, ctx context.Context, node, price, planID, versionID, planPrice uuid.UUID, longTerm bool, balanceCents int64) (user, orderID uuid.UUID) {
	t.Helper()
	user = e.mkUser(t, ctx)
	co := Checkout{}
	if balanceCents > 0 {
		e.giveBalance(t, ctx, user, balanceCents)
		co.UseBalance = money.FromCents(balanceCents)
	}
	sub := e.provision(t, ctx, user, planID, versionID, planPrice, 3000)
	admin := asAdmin(ctx, e.mkUser(t, ctx))
	exp := time.Now().Add(72 * time.Hour)
	g, err := e.subs.CreateNodeGrant(admin, subsvc.NodeGrantInput{NodeID: node, UserID: user, SubscriptionID: &sub.ID, ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: price, Checkout: co})
	if err != nil {
		t.Fatal(err)
	}
	if longTerm {
		if _, err := e.subs.UpdateNodeGrant(admin, g.ID, subsvc.NodeGrantPatch{ClearExpiry: true}); err != nil {
			t.Fatalf("改成长期有效: %v", err)
		}
	}
	return user, c.OrderID
}

func (e *env) nodeRefunds(t *testing.T, ctx context.Context, orderID uuid.UUID) int64 {
	t.Helper()
	return e.count(t, ctx, `SELECT count(*) FROM ledger_transactions WHERE kind = ? AND source_type = 'order' AND source_id = ?`,
		string(ledgersvc.KindNodePurchaseRefund), orderID)
}

func TestNodePurchaseEmptyFulfilmentRefundsOncePG(t *testing.T) {
	e, ctx := newEnv(t)
	alerts := &spyAlerts{}
	e.svc.UseAlerts(alerts)
	e.mkPayProvider(t, ctx, "epay-nref")
	node, price, planID, versionID, planPrice := nodeRefundFixture(t, e, ctx)

	// 对照：授权没被改，付款后照常顺延、不退
	ctrlUser, ctrlOrder := pendingRenewalThenLongTerm(t, e, ctx, node, price, planID, versionID, planPrice, false)
	if !ackOK(e.payAndNotify(t, ctx, ctrlUser, ctrlOrder, "epay-nref", "ref-nref-ctrl")) {
		t.Fatal("对照回调未确认")
	}
	if n := e.nodeRefunds(t, ctx, ctrlOrder); n != 0 {
		t.Fatalf("照常开通的单不该退，退了 %d 笔", n)
	}
	mustEq(t, "对照余额", e.balanceOf(t, ctx, ctrlUser), dec("0"))

	user, orderID := pendingRenewalThenLongTerm(t, e, ctx, node, price, planID, versionID, planPrice, true)
	intent, err := e.svc.Pay(asUser(ctx, user), PayInput{OrderID: orderID, Provider: "epay-nref"})
	if err != nil {
		t.Fatal(err)
	}
	cents, err := money.ToCents(intent.Amount)
	if err != nil {
		t.Fatal(err)
	}
	notify := func(ref string) {
		t.Helper()
		if _, err := e.payments.HandleWebhook(ctx, "epay-nref", epayInbound(ref, intent.OutTradeNo, cents)); err != nil {
			t.Fatalf("回调 %s: %v", ref, err)
		}
	}
	notify("ref-nref-1")
	if o := e.order(t, ctx, orderID); o.Status != StatusFulfilled {
		t.Fatalf("订单状态 %s", o.Status)
	}
	if end, _ := grantEnd(t, e, ctx, user); end != nil {
		t.Fatalf("授权该还是长期有效，实际到期 %v", end)
	}
	mustEq(t, "退回余额", e.balanceOf(t, ctx, user), dec("10"))
	// 同一笔回调重放、同一单再来一笔渠道收款（多付的进待处理到账）：都不再退
	notify("ref-nref-1")
	notify("ref-nref-2")
	if n := e.nodeRefunds(t, ctx, orderID); n != 1 {
		t.Fatalf("同一单该只退 1 笔，实际 %d", n)
	}
	mustEq(t, "重放后余额", e.balanceOf(t, ctx, user), dec("10"))
	if len(alerts.got) != 1 || alerts.got[0].Key != "node_purchase_refund:"+orderID.String() {
		t.Fatalf("告警 %+v，期望这一单一条", alerts.got)
	}
	// 部分余额 + 手续费：总额 10，余额抵 3，渠道付 7.44（7 + 手续费 0.30 + 7×2%）。退订单总额 10 进余额（不是只退渠道那 7），
	// 手续费 0.44 照记手续费收入、不退
	e.setPayFee(t, ctx, "epay-nref", "0.30", "2")
	feeBefore := e.platformBalance(t, ctx, ledgersvc.PlatformRevenue, ledgersvc.RefSurcharge)
	mixUser, mixOrder := pendingRenewalWithBalance(t, e, ctx, node, price, planID, versionID, planPrice, true, 300)
	mustEq(t, "下单后余额", e.balanceOf(t, ctx, mixUser), dec("0"))
	mixIntent, err := e.svc.Pay(asUser(ctx, mixUser), PayInput{OrderID: mixOrder, Provider: "epay-nref"})
	if err != nil {
		t.Fatal(err)
	}
	mustEq(t, "渠道应付", mixIntent.Amount, dec("7.44"))
	mustEq(t, "手续费", mixIntent.Surcharge, dec("0.44"))
	if _, err := e.payments.HandleWebhook(ctx, "epay-nref", epayInbound("ref-nref-mix", mixIntent.OutTradeNo, 744)); err != nil {
		t.Fatal(err)
	}
	mustEq(t, "部分余额单退回余额", e.balanceOf(t, ctx, mixUser), dec("10"))
	mustEq(t, "手续费收入照留", e.platformBalance(t, ctx, ledgersvc.PlatformRevenue, ledgersvc.RefSurcharge).Sub(feeBefore), dec("0.44"))
	if n := e.nodeRefunds(t, ctx, mixOrder); n != 1 {
		t.Fatalf("部分余额单该退 1 笔，实际 %d", n)
	}
	e.assertNoDrift(t, ctx)

	// 账本层兜底：直接再记一笔同来源的退款被唯一索引拒绝
	if _, err := e.ledger.Post(ctx, ledgersvc.Posting{
		Kind: ledgersvc.KindNodePurchaseRefund, SourceType: ledgersvc.SourceOrder, SourceID: orderID, Memo: "重复",
		Legs: []ledgersvc.Leg{
			{Account: ledgersvc.PlatformAccount(ledgersvc.PlatformRevenue, ledgersvc.RefMain), Direction: ledgersvc.Debit, Amount: dec("10")},
			{Account: ledgersvc.UserAccount(ledgersvc.UserBalance, user), Direction: ledgersvc.Credit, Amount: dec("10")},
		},
	}); err == nil {
		t.Fatal("同一单第二笔 node_purchase_refund 应被拒")
	}
}

// 同一单的几笔回调同时到（同一笔重放、换个流水号再付一次）：只有一个结算走到履约，只退一次。
func TestNodePurchaseEmptyFulfilmentConcurrentSettleRefundsOncePG(t *testing.T) {
	e, ctx := newCommitEnv(t)
	t.Cleanup(func() { testkit.Truncate(t, testkit.DB(t), "node_products", "nodes", "servers") })
	e.svc.UseAlerts(&spyAlerts{})
	e.mkPayProvider(t, ctx, "epay-nrefc")
	node, price, planID, versionID, planPrice := nodeRefundFixture(t, e, ctx)

	for i := range 10 {
		user, orderID := pendingRenewalThenLongTerm(t, e, ctx, node, price, planID, versionID, planPrice, true)
		intent, err := e.svc.Pay(asUser(ctx, user), PayInput{OrderID: orderID, Provider: "epay-nrefc"})
		if err != nil {
			t.Fatal(err)
		}
		cents, err := money.ToCents(intent.Amount)
		if err != nil {
			t.Fatal(err)
		}
		hook := func(ref string) func() error {
			return func() error {
				_, err := e.payments.HandleWebhook(ctx, "epay-nrefc", epayInbound(ref, intent.OutTradeNo, cents))
				return err
			}
		}
		a, b := "ref-a-"+randHex(8), "ref-b-"+randHex(8)
		for k, err := range raceZeroPay(hook(a), hook(a), hook(b), hook(b)) {
			if err != nil {
				t.Logf("第 %d 轮第 %d 个回调：%v（渠道会重推）", i, k, err)
			}
		}
		// 回调失败的渠道会重推：补推一遍，结果不变
		_ = hook(a)()
		_ = hook(b)()
		if n := e.nodeRefunds(t, ctx, orderID); n != 1 {
			t.Fatalf("第 %d 轮同一单该只退 1 笔，实际 %d", i, n)
		}
		mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("10"))
	}
	e.assertNoDrift(t, ctx)
}
