package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

type refundSpy struct{ got []NodeRefundNotice }

func (s *refundSpy) NodeGrantRefunded(_ context.Context, n NodeRefundNotice) error {
	s.got = append(s.got, n)
	return nil
}

// nodeSaleFixture 是一个在售节点：月付 10 元、季付 27 元两档，买家要持有同一个套餐。
type nodeSaleFixture struct {
	node, product, month, quarter uuid.UUID
	planID, versionID, planPrice  uuid.UUID
}

func mkNodeSale(t *testing.T, e *env, ctx context.Context, cat *catalogsvc.Service, name string) nodeSaleFixture {
	t.Helper()
	f := nodeSaleFixture{node: e.mkNode(t, ctx, name)}
	f.planID, f.versionID, f.planPrice = e.mkPlan(t, ctx, 3000, "month")
	e.mustExec(t, ctx, `UPDATE nodes SET allow_standalone_sale = true WHERE id = ?`, f.node)
	prod, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{
		PlanID: f.planID, NodeID: f.node, Name: name, AllowNew: true, AllowRenewal: true,
		Prices: []catalogsvc.NodePriceInput{
			{Interval: "month", IntervalCount: 1, Amount: dec("10")},
			{Interval: "month", IntervalCount: 3, Amount: dec("27")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.product = prod.ID
	for _, p := range prod.Prices {
		if p.IntervalCount == 1 {
			f.month = p.ID
		} else {
			f.quarter = p.ID
		}
	}
	return f
}

// buyNode 让 user 买（或续）一档并付款履约，返回订单。
func (e *env) buyNode(t *testing.T, ctx context.Context, user, price uuid.UUID, ref string) Created {
	t.Helper()
	c, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: price})
	if err != nil {
		t.Fatal(err)
	}
	if !ackOK(e.payAndNotify(t, ctx, user, c.OrderID, "epay-ns", ref)) {
		t.Fatal("回调未确认")
	}
	return c
}

func (e *env) grantEndOf(t *testing.T, ctx context.Context, node, user uuid.UUID) time.Time {
	t.Helper()
	var end time.Time
	if err := e.row(ctx, `SELECT expires_at FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, node, user).Scan(&end); err != nil {
		t.Fatal(err)
	}
	return end
}

func (e *env) fulfilledAt(t *testing.T, ctx context.Context, orderID uuid.UUID) time.Time {
	t.Helper()
	var at time.Time
	if err := e.row(ctx, `SELECT fulfilled_at FROM orders WHERE id = ?`, orderID).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

// TestNodeSalesRefundPG：删节点时的授权退款——当天、中途、最后一天、续过两次；后台送的只作废；
// 预检合计等于实际入账；合计对不上 409 带新数且不动任何东西；重复收尾只退一次；订单与账本照常显示原名。
func TestNodeSalesRefundPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "东京专线")

	// once：买一个月；twice：买一个月后续了两次（再一个月、再一个季度）；gift：后台送的
	once, twice, gift := e.mkUser(t, ctx), e.mkUser(t, ctx), e.mkUser(t, ctx)
	for _, u := range []uuid.UUID{once, twice, gift} {
		e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	}
	o1 := e.buyNode(t, ctx, once, f.month, "ns-1")
	t1 := e.buyNode(t, ctx, twice, f.month, "ns-2")
	e.buyNode(t, ctx, twice, f.month, "ns-3")
	e.buyNode(t, ctx, twice, f.quarter, "ns-4")
	giftEnd := time.Now().Add(20 * 24 * time.Hour)
	if _, err := e.subs.CreateNodeGrant(ctx, subsvc.NodeGrantInput{NodeID: f.node, UserID: gift, ExpiresAt: &giftEnd}); err != nil {
		t.Fatal(err)
	}

	start := e.fulfilledAt(t, ctx, o1.OrderID)
	end := e.grantEndOf(t, ctx, f.node, once)
	days := int64(end.Sub(start).Round(time.Hour).Hours() / 24) // 这个月的天数：28–31
	tStart := e.fulfilledAt(t, ctx, t1.OrderID)

	cases := []struct {
		name       string
		at         time.Time
		once, twic int64 // 期望的分
	}{
		// 当天买当天删：没满一天按没用算，全退；twice 三张单都没开始用，10 + 10 + 27 元全退
		{"当天", start.Add(time.Hour), 1000, 4700},
		// 第 10 天：once 还剩 days−10 天；twice 第一张单同样，后两张全退
		{"第 10 天", start.Add(10*24*time.Hour + time.Hour), 1000 * (days - 10) / days, 1000*(days-10)/days + 3700},
		// 最后一天（还剩 2 小时）：剩一天
		{"最后一天", end.Add(-2 * time.Hour), 1000 / days, 1000/days + 3700},
	}
	for _, tc := range cases {
		e.svc.now = func() time.Time { return tc.at }
		// tStart 比 start 晚几毫秒，「第 10 天」与「最后一天」都不会跨过 twice 的整天边界
		if tStart.Sub(start) > time.Minute {
			t.Fatalf("两笔购买相隔太久：%s", tStart.Sub(start))
		}
		p, err := e.svc.PreviewNodeSales(ctx, f.node)
		if err != nil {
			t.Fatal(err)
		}
		got := map[uuid.UUID]decimal.Decimal{}
		for _, r := range p.Refunds {
			got[r.UserID] = r.Amount
		}
		mustEq(t, tc.name+" once", got[once], cents(tc.once))
		mustEq(t, tc.name+" twice", got[twice], cents(tc.twic))
		mustEq(t, tc.name+" 合计", p.RefundTotal, cents(tc.once+tc.twic))
		if len(p.Refunds) != 2 || p.VoidOnly != 1 || len(p.ActiveProducts) != 1 || p.ActiveProducts[0] != "东京专线" {
			t.Fatalf("%s：%+v", tc.name, p)
		}
	}

	// 按「第 10 天」删：先带错的合计，409 带新数，什么都不动
	e.svc.now = func() time.Time { return cases[1].at }
	spy := &refundSpy{}
	e.svc.UseNodeRefundNotifier(spy)
	want, err := e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.WindDownNodeSales(ctx, f.node, "东京专线", want.RefundTotal.Add(cents(1)))
	if codeOf(err) != errs.Conflict {
		t.Fatalf("合计对不上应 409，得 %v", err)
	}
	if fe := errs.As(err); fe.Fields["reason"] != ReasonRefundChanged || fe.Fields["refund_total"] != want.RefundTotal.Shift(2).String() || fe.Fields["refund_users"] != "2" {
		t.Fatalf("409 的 fields %+v", fe.Fields)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_grants WHERE node_id = ? AND status = 'active'`, f.node); n != 3 {
		t.Fatalf("对不上时不该收回授权：剩 %d 条有效", n)
	}

	before := map[uuid.UUID]decimal.Decimal{once: e.balanceOf(t, ctx, once), twice: e.balanceOf(t, ctx, twice), gift: e.balanceOf(t, ctx, gift)}
	done, err := e.svc.WindDownNodeSales(ctx, f.node, "东京专线", want.RefundTotal)
	if err != nil {
		t.Fatal(err)
	}
	mustEq(t, "实退合计", done.RefundTotal, want.RefundTotal)
	posted := decimal.Zero
	for _, u := range []uuid.UUID{once, twice, gift} {
		posted = posted.Add(e.balanceOf(t, ctx, u).Sub(before[u]))
	}
	mustEq(t, "余额增加合计 = 预检合计", posted, want.RefundTotal)
	mustEq(t, "后台送的不退", e.balanceOf(t, ctx, gift), before[gift])
	if n := e.count(t, ctx, `SELECT count(*) FROM ledger_transactions WHERE kind = ? AND source_type = ?`, string(ledgersvc.KindNodeGrantRefund), ledgersvc.SourceNodeGrant); n != 2 {
		t.Fatalf("退款分录 %d 笔，应 2 笔", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_grants WHERE node_id = ? AND status = 'revoked'`, f.node); n != 3 {
		t.Fatalf("应收回 3 条授权，收回 %d 条", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_products WHERE id = ? AND status = 'archived'`, f.product); n != 1 {
		t.Fatal("商品应下架")
	}
	if len(spy.got) != 2 || spy.got[0].NodeName != "东京专线" {
		t.Fatalf("通知 %+v", spy.got)
	}
	e.assertNoDrift(t, ctx)

	// 重复收尾：授权都已收回，没有可退的；带旧合计回 409，带 0 什么都不退
	if _, err := e.svc.WindDownNodeSales(ctx, f.node, "东京专线", want.RefundTotal); codeOf(err) != errs.Conflict {
		t.Fatalf("重复删带旧合计应 409，得 %v", err)
	}
	again, err := e.svc.WindDownNodeSales(ctx, f.node, "东京专线", decimal.Zero)
	if err != nil || len(again.Refunds) != 0 {
		t.Fatalf("重复收尾 %+v %v", again, err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM ledger_transactions WHERE kind = ?`, string(ledgersvc.KindNodeGrantRefund)); n != 2 {
		t.Fatalf("重复收尾后退款分录 %d 笔，应仍是 2 笔", n)
	}

	// 订单照常显示原来的商品名
	if name := e.strCol(t, ctx, `SELECT snapshot_name FROM order_items WHERE order_id = ?`, o1.OrderID); name == "" {
		t.Fatal("订单行的商品名不应丢")
	}
}

// TestNodeSalesRefundOnlyCurrentGrantPG：收回过又重新买的，只按现在这条授权之后的购买单退；没开始用的续费单全退。
func TestNodeSalesRefundOnlyCurrentGrantPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "首尔专线")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)

	e.buyNode(t, ctx, u, f.quarter, "nr-1")
	var old uuid.UUID
	if err := e.row(ctx, `SELECT id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, f.node, u).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if err := e.subs.RevokeNodeGrant(ctx, old); err != nil {
		t.Fatal(err)
	}
	// 收回的那条之后才买的：收回时刻早于这张单的履约时刻
	time.Sleep(5 * time.Millisecond)
	e.buyNode(t, ctx, u, f.month, "nr-2")

	e.svc.now = func() time.Time { return time.Now().Add(time.Hour) }
	p, err := e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	// 只退新买的那个月 10 元；收回前那季度的 27 元不算
	mustEq(t, "只算现在这条授权", p.RefundTotal, dec("10"))
}

// TestNodeSalesRefundIgnoresGrantTrafficPG：删节点退款只按剩余天数算，与授权本期用了多少流量无关（00183 的独立节点流量）：
// 同时买的两人，一个本期已用满（节点已停）、一个没用，退的一样多；收回后流量列留在作废的授权上，不再影响别的。
func TestNodeSalesRefundIgnoresGrantTrafficPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "大阪专线")
	heavy, light := e.mkUser(t, ctx), e.mkUser(t, ctx)
	for i, u := range []uuid.UUID{heavy, light} {
		e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
		e.buyNode(t, ctx, u, f.month, fmt.Sprintf("nt-%d", i))
	}
	e.mustExec(t, ctx, `UPDATE node_grants SET traffic_used = traffic_limit + 12345 WHERE node_id = ? AND user_id = ?`, f.node, heavy)
	if n := e.count(t, ctx, `SELECT count(*) FROM node_grants WHERE node_id = ? AND traffic_limit = 107374182400`, f.node); n != 2 {
		t.Fatalf("两条授权都应带 100G：%d", n)
	}

	e.svc.now = func() time.Time { return time.Now().Add(10*24*time.Hour + time.Hour) }
	p, err := e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]decimal.Decimal{}
	for _, r := range p.Refunds {
		got[r.UserID] = r.Amount
	}
	if got[heavy].IsZero() || !got[heavy].Equal(got[light]) {
		t.Fatalf("用满的与没用的应退一样多且不为 0：%s / %s", got[heavy], got[light])
	}
	done, err := e.svc.WindDownNodeSales(ctx, f.node, "大阪专线", p.RefundTotal)
	if err != nil {
		t.Fatal(err)
	}
	mustEq(t, "实退合计", done.RefundTotal, got[heavy].Add(got[light]))
	if n := e.count(t, ctx, `SELECT count(*) FROM node_grants WHERE node_id = ? AND status = 'revoked' AND traffic_limit IS NOT NULL`, f.node); n != 2 {
		t.Fatalf("应收回 2 条：%d", n)
	}
	e.assertNoDrift(t, ctx)
}
