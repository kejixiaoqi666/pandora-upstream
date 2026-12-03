package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	noderepo "github.com/aegispanel/aegis/internal/module/node/repo"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// nodeShopEnv 在订单测试环境上接一个真的 node service（同一个库与事务）：给 catalog 的商品提供节点事实、给 subscription 的授权提供节点名。
// 返回订单环境里的 catalog service（商品表属它）。
func nodeShopEnv(t *testing.T, e *env) *catalogsvc.Service {
	t.Helper()
	d := testkit.DB(t)
	_, rdb := testkit.Redis(t)
	ns := nodesvc.New(noderepo.New(d), e.txm, e.svc.audit.(*auditsvc.Service), rdb)
	ns.UseDevices(nil, nil, e.users, nil)
	e.subs.UseGrantNodes(ns)
	cat := e.svc.catalog.(*catalogsvc.Service)
	cat.UseSaleNodes(ns)
	return cat
}

// mkNode 插一个服务中的节点，返回 id。
func (e *env) mkNode(t *testing.T, ctx context.Context, name string) uuid.UUID {
	t.Helper()
	var server, node uuid.UUID
	if err := e.row(ctx, `INSERT INTO servers (name, status, last_heartbeat_at) VALUES (?, 'ready', now()) RETURNING id`, "srv-"+randHex(8)).Scan(&server); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO nodes (name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4,
		protocol_schema_version, protocol_config) VALUES (?, ?, ?, 'active', 'vless', 'node.example.test', 24001, 'tcp', 1, '{}'::jsonb) RETURNING id`,
		name+"-"+randHex(6), name, server).Scan(&node); err != nil {
		t.Fatal(err)
	}
	return node
}

func grantEnd(t *testing.T, e *env, ctx context.Context, user uuid.UUID) (*time.Time, string) {
	t.Helper()
	list, err := e.subs.ListUserNodeGrants(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range list {
		if g.Effective {
			return g.ExpiresAt, g.Source
		}
	}
	return nil, ""
}

// TestNodeOrderLifecyclePG：买独立节点的完整链路——报价、下单、付款履约、续费顺延、商品下架后到账不开通。
func TestNodeOrderLifecyclePG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-node")

	node := e.mkNode(t, ctx, "日本专线")
	planID, versionID, planPrice := e.mkPlan(t, ctx, 3000, "month")
	if err := e.exec(ctx, `UPDATE nodes SET allow_standalone_sale = true WHERE id = ?`, node); err != nil {
		t.Fatal(err)
	}
	prod, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{
		PlanID: planID,
		NodeID: node, Name: "日本专线", Description: "独享", AllowNew: true, AllowRenewal: true,
		Prices: []catalogsvc.NodePriceInput{
			{Interval: "month", IntervalCount: 1, Amount: dec("10")},
			{Interval: "month", IntervalCount: 3, Amount: dec("27")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{NodeID: node}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("新商品缺套餐应拒绝，得 %v", err)
	}
	// 挂已删除的套餐也拒（PR #79 审查建议）
	gonePlan, _, _ := e.mkPlan(t, ctx, 3000, "month")
	if err := e.exec(ctx, `UPDATE plans SET deleted_at = now(), visibility = 'hidden', recommended = false, allow_new_purchase = false,
		allow_renewal = false, allow_upgrade = false WHERE id = ?`, gonePlan); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{PlanID: gonePlan, NodeID: node, Name: "挂已删套餐",
		Prices: []catalogsvc.NodePriceInput{{Interval: "month", IntervalCount: 1, Amount: dec("10")}}}); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("挂已删除的套餐应 422，得 %v", err)
	}
	var monthPrice, quarterPrice uuid.UUID
	for _, p := range prod.Prices {
		if p.IntervalCount == 1 {
			monthPrice = p.ID
		} else {
			quarterPrice = p.ID
		}
	}

	// 没有生效订阅：报价与下单都拒
	noSub := e.mkUser(t, ctx)
	if _, err := e.svc.Quote(asUser(ctx, noSub), QuoteInput{Action: QuoteNode, NodeProductID: &prod.ID}); codeOf(err) != errs.Conflict {
		t.Fatalf("无订阅报价应 409，得 %v", err)
	}
	if _, err := e.svc.CreateNodeOrder(asUser(ctx, noSub), NodeOrderInput{PriceID: monthPrice}); err == nil {
		t.Fatal("无订阅下单应失败")
	}

	// 遗留商品不强行归属，节点总开关默认关闭也保持旧购买规则。
	var legacyProduct, legacyPrice uuid.UUID
	if err := e.row(ctx, `INSERT INTO node_products (node_id, name) VALUES (?, '旧节点商品') RETURNING id`, node).Scan(&legacyProduct); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO node_product_prices (product_id, billing_interval, interval_count, unit_amount) VALUES (?, 'month', 1, 10) RETURNING id`, legacyProduct).Scan(&legacyPrice); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE nodes SET allow_standalone_sale = false WHERE id = ?`, node); err != nil {
		t.Fatal(err)
	}
	if archived, err := cat.NodeProductArchived(ctx, legacyProduct); err != nil || archived {
		t.Fatalf("旧商品不应停卖：%v %v", archived, err)
	}
	if err := e.exec(ctx, `UPDATE nodes SET allow_standalone_sale = true WHERE id = ?`, node); err != nil {
		t.Fatal(err)
	}

	// 持有别的套餐也不能跨套餐购买。
	other := e.mkUser(t, ctx)
	otherPlan, otherVersion, otherPrice := e.mkPlan(t, ctx, 2000, "month")
	e.provision(t, ctx, other, otherPlan, otherVersion, otherPrice, 2000)
	if _, err := e.svc.nodePurchaseOffer(ctx, other, monthPrice, false); codeOf(err) != errs.Conflict {
		t.Fatalf("跨套餐购买应 409，得 %v", err)
	}
	items, err := e.svc.NodeShop(asUser(ctx, other))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.ID == prod.ID {
			t.Fatal("商品不应对其他套餐买家展示")
		}
	}

	// 节点总开关关闭后不出售，商品记录不删除。
	if err := e.exec(ctx, `UPDATE nodes SET allow_standalone_sale = false WHERE id = ?`, node); err != nil {
		t.Fatal(err)
	}
	if archived, err := cat.NodeProductArchived(ctx, prod.ID); err != nil || !archived {
		t.Fatalf("关闭后应阻止付款：%v %v", archived, err)
	}
	if err := e.exec(ctx, `UPDATE nodes SET allow_standalone_sale = true WHERE id = ?`, node); err != nil {
		t.Fatal(err)
	}

	// 有订阅的买家
	user := e.mkUser(t, ctx)
	userSub := e.provision(t, ctx, user, planID, versionID, planPrice, 3000)

	q, err := e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteNode, NodeProductID: &prod.ID})
	if err != nil || len(q.Quotes) != 2 {
		t.Fatalf("报价 %+v %v", q, err)
	}
	for _, line := range q.Quotes {
		if line.NodeProductID == nil || line.PlanID != nil || line.PeriodEnd == nil || line.PreviousEnd != nil {
			t.Fatalf("报价行 %+v", line)
		}
	}
	// 优惠码给了：报价不失败，写明原因
	qc, err := e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteNode, NodeProductID: &prod.ID, CouponCode: "ANY"})
	if err != nil || qc.Quotes[0].CouponError == nil {
		t.Fatalf("带优惠码的报价 %+v %v", qc, err)
	}
	if _, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: monthPrice, Checkout: Checkout{CouponCode: "ANY"}}); err == nil {
		t.Fatal("节点购买带优惠码应被拒")
	}

	// 下单
	c, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: monthPrice})
	if err != nil {
		t.Fatal(err)
	}
	mustEq(t, "Total", c.Total, dec("10"))
	o := e.order(t, ctx, c.OrderID)
	// 节点单记下节点放进哪一份：没选就是买家名下合格的那份
	if o.Kind != KindNode || o.SubscriptionID == nil || *o.SubscriptionID != userSub.ID {
		t.Fatalf("订单形状 %+v", o)
	}
	// 同一商品已有待付单：拒
	if _, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: quarterPrice}); codeOf(err) != errs.OrderPending {
		t.Fatalf("重复下单应 order_pending，得 %v", err)
	}

	// 付款：节点出现在买家名下，来源 order，到期约一个月后
	if !ackOK(e.payAndNotify(t, ctx, user, c.OrderID, "epay-node", "ref-node-1")) {
		t.Fatal("回调未确认")
	}
	if got := e.order(t, ctx, c.OrderID); got.Status != StatusFulfilled {
		t.Fatalf("订单状态 %s", got.Status)
	}
	end1, src := grantEnd(t, e, ctx, user)
	if end1 == nil || src != subsvc.NodeGrantSourceOrder {
		t.Fatalf("授权 end=%v source=%s", end1, src)
	}
	if d := time.Until(*end1); d < 27*24*time.Hour || d > 32*24*time.Hour {
		t.Fatalf("到期应在一个月后，还剩 %s", d)
	}
	shop, err := e.svc.NodeShop(asUser(ctx, user))
	if err != nil {
		t.Fatal(err)
	}
	foundProduct := false
	for _, item := range shop {
		if item.ID == prod.ID {
			foundProduct = item.Held
		}
	}
	if !foundProduct {
		t.Fatal("已购买商品应显示持有")
	}

	// 续费：报价从原到期日起算；付款后在原到期日上顺延一个季度
	q2, err := e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteNode, NodeProductID: &prod.ID})
	if err != nil || q2.Quotes[0].PreviousEnd == nil {
		t.Fatalf("续费报价 %+v %v", q2, err)
	}
	c2, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: quarterPrice})
	if err != nil {
		t.Fatal(err)
	}
	if !ackOK(e.payAndNotify(t, ctx, user, c2.OrderID, "epay-node", "ref-node-2")) {
		t.Fatal("续费回调未确认")
	}
	end2, _ := grantEnd(t, e, ctx, user)
	if end2 == nil || end2.Sub(*end1) < 88*24*time.Hour || end2.Sub(*end1) > 93*24*time.Hour {
		t.Fatalf("续费应在原到期日上加一个季度：%v → %v", end1, end2)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_grants WHERE user_id = ? AND status = 'active'`, user); n != 1 {
		t.Fatalf("同一用户同一节点应只有一条有效授权，得 %d", n)
	}

	// 下架：新买被拒；下架前已发起支付的待付单到账后不开通，钱转余额；下架后才想付的直接拒
	other = e.mkUser(t, ctx)
	e.provision(t, ctx, other, planID, versionID, planPrice, 3000)
	c3, err := e.svc.CreateNodeOrder(asUser(ctx, other), NodeOrderInput{PriceID: monthPrice})
	if err != nil {
		t.Fatal(err)
	}
	intent, err := e.svc.Pay(asUser(ctx, other), PayInput{OrderID: c3.OrderID, Provider: "epay-node"})
	if err != nil {
		t.Fatal(err)
	}
	late := e.mkUser(t, ctx)
	e.provision(t, ctx, late, planID, versionID, planPrice, 3000)
	c4, err := e.svc.CreateNodeOrder(asUser(ctx, late), NodeOrderInput{PriceID: monthPrice})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.ArchiveNodeProduct(ctx, prod.ID, prod.RowVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Pay(asUser(ctx, late), PayInput{OrderID: c4.OrderID, Provider: "epay-node"}); codeOf(err) != errs.OrderLapsed {
		t.Fatalf("下架后发起支付应 order_lapsed，得 %v", err)
	}
	third := e.mkUser(t, ctx)
	e.provision(t, ctx, third, planID, versionID, planPrice, 3000)
	if _, err := e.svc.CreateNodeOrder(asUser(ctx, third), NodeOrderInput{PriceID: monthPrice}); err == nil {
		t.Fatal("下架后不能新买")
	}
	before := e.balanceOf(t, ctx, other)
	cents, err := money.ToCents(intent.Amount)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.payments.HandleWebhook(ctx, "epay-node", epayInbound("ref-node-3", intent.OutTradeNo, cents)); err != nil {
		t.Fatalf("回调: %v", err)
	}
	if got := e.order(t, ctx, c3.OrderID); got.Status == StatusFulfilled {
		t.Fatalf("下架后到账的订单不该开通，状态 %s", got.Status)
	}
	if end, _ := grantEnd(t, e, ctx, other); end != nil {
		t.Fatal("下架后到账不该授权")
	}
	mustEq(t, "余额转入", e.balanceOf(t, ctx, other).Sub(before), dec("10"))
	e.assertNoDrift(t, ctx)
}

// TestNodeShopNeedsLivePlanPG：独立节点卖给有生效套餐的买家，一次性套餐也算（用户 2026-12-02 定「有套餐就能买」，
// 取代 11-11 的「一次性不算」）；商品能挂一次性套餐；手里没有生效套餐的看不到、买不了，已持有的照样能续。
// 改前一次性套餐买家看不到、买不了，挂一次性套餐的商品建不出来。
func TestNodeShopNeedsLivePlanPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)

	node := e.mkNode(t, ctx, "家宽独享")
	e.mustExec(t, ctx, `UPDATE nodes SET allow_standalone_sale = true WHERE id = ?`, node)
	otPlan, otVersion, otPrice := e.mkOneTimePlan(t, ctx, 1000, 100*gib, nil)
	otProd, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{
		PlanID: otPlan, NodeID: node, Name: "家宽独享", AllowNew: true, AllowRenewal: true,
		Prices: []catalogsvc.NodePriceInput{{Interval: "month", IntervalCount: 1, Amount: dec("10")}},
	})
	if err != nil {
		t.Fatalf("挂一次性套餐应能建：%v", err)
	}
	if otProd.TrafficBytes == nil || *otProd.TrafficBytes != catalogsvc.DefaultNodeTraffic {
		t.Fatalf("新建商品每月流量缺省应为 100G，得 %v", otProd.TrafficBytes)
	}

	// 没挂套餐的旧商品
	var legacy, legacyPrice uuid.UUID
	if err := e.row(ctx, `INSERT INTO node_products (node_id, name) VALUES (?, '旧家宽') RETURNING id`, node).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO node_product_prices (product_id, billing_interval, interval_count, unit_amount) VALUES (?, 'month', 1, 10) RETURNING id`, legacy).Scan(&legacyPrice); err != nil {
		t.Fatal(err)
	}
	listed := func(user, product uuid.UUID) bool {
		items, err := e.svc.NodeShop(asUser(ctx, user))
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range items {
			if it.ID == product {
				return true
			}
		}
		return false
	}

	// 手里没有生效套餐：看不到、买不了
	none := e.mkUser(t, ctx)
	if _, err := e.svc.nodePurchaseOffer(ctx, none, legacyPrice, false); codeOf(err) != errs.Conflict {
		t.Fatalf("没有生效套餐买旧商品应 409，得 %v", err)
	}
	if listed(none, legacy) {
		t.Fatal("没有生效套餐不应看到独立节点")
	}

	// 只有一次性套餐：看得到、能买（旧商品与挂这个一次性套餐的都行）
	oneTime := e.mkUser(t, ctx)
	e.provision(t, ctx, oneTime, otPlan, otVersion, otPrice, 1000)
	if _, err := e.svc.nodePurchaseOffer(ctx, oneTime, legacyPrice, false); err != nil {
		t.Fatalf("一次性套餐买家应能买旧商品：%v", err)
	}
	if _, err := e.svc.nodePurchaseOffer(ctx, oneTime, otProd.Prices[0].ID, false); err != nil {
		t.Fatalf("一次性套餐买家应能买挂这个套餐的商品：%v", err)
	}
	if !listed(oneTime, legacy) || !listed(oneTime, otProd.ID) {
		t.Fatal("一次性套餐买家应看到独立节点")
	}

	// 已持有授权、手里没有生效套餐：可以续费（买了之后普通套餐过期不影响节点，2026-11-21 定），商品列表也还在
	e.mustExec(t, ctx, `INSERT INTO node_grants (node_id, user_id, source, status, expires_at) VALUES (?, ?, 'admin', 'active', now() + interval '10 days')`, node, none)
	if o, err := e.svc.nodePurchaseOffer(ctx, none, legacyPrice, false); err != nil || !o.Renewal {
		t.Fatalf("持有节点的买家续费应放行，得 %+v %v", o, err)
	}
	if !listed(none, legacy) {
		t.Fatal("持有节点的买家应还能看到商品用来续费")
	}

	// 有生效订阅套餐：看得到、能买
	timed := e.mkUser(t, ctx)
	planID, versionID, planPrice := e.mkPlan(t, ctx, 3000, "month")
	e.provision(t, ctx, timed, planID, versionID, planPrice, 3000)
	if _, err := e.svc.nodePurchaseOffer(ctx, timed, legacyPrice, false); err != nil {
		t.Fatalf("订阅套餐买家应能买旧商品：%v", err)
	}
	if !listed(timed, legacy) {
		t.Fatal("订阅套餐买家应看到独立节点")
	}
	// 挂在一次性套餐下的商品仍只卖给那个套餐的买家
	if _, err := e.svc.nodePurchaseOffer(ctx, timed, otProd.Prices[0].ID, false); codeOf(err) != errs.Conflict {
		t.Fatalf("别的套餐的买家买挂一次性套餐的商品应 409，得 %v", err)
	}
	if listed(timed, otProd.ID) {
		t.Fatal("别的套餐的买家不应看到挂一次性套餐的商品")
	}
}
