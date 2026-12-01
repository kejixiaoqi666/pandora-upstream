package service

import (
	"testing"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
)

// 单买节点续费（待拍板第 90 项，Puck 12-01 定 A）：节点放的那一份已过期、冻住的流量也用完了，续了也用不上：
//   - 名下没有正在用的那份时，报价提示先续套餐（renewal_needs_plan）；
//   - 有正在用的那份时报价不提示，付款履约把授权改绑过去（到期最晚的那份），记审计，节点在那份上照常用。
//
// 改前续费沿用原来绑的那份，授权顺延了却还绑在用尽的那份上，节点进不了名单。
func TestNodeRenewalRebindsFromExhaustedPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-node-rb")

	node := e.mkNode(t, ctx, "香港专线")
	planID, versionID, planPrice := e.mkPlan(t, ctx, 3000, "month")
	if err := e.exec(ctx, `UPDATE nodes SET allow_standalone_sale = true WHERE id = ?`, node); err != nil {
		t.Fatal(err)
	}
	prod, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{
		PlanID: planID, NodeID: node, Name: "香港专线", AllowNew: true, AllowRenewal: true,
		Prices: []catalogsvc.NodePriceInput{{Interval: "month", IntervalCount: 1, Amount: dec("10")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	price := prod.Prices[0].ID

	user := e.mkUser(t, ctx)
	old := e.provision(t, ctx, user, planID, versionID, planPrice, 3000)
	c, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: price})
	if err != nil {
		t.Fatal(err)
	}
	if !ackOK(e.payAndNotify(t, ctx, user, c.OrderID, "epay-node-rb", "ref-rb-1")) {
		t.Fatal("回调未确认")
	}
	boundTo := func() uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := e.row(ctx, `SELECT subscription_id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, node, user).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if got := boundTo(); got != old.ID {
		t.Fatalf("首次购买应放在原来那份：%s", got)
	}

	// 原来那份过期两天（过了滚动宽限），冻住的最后一期流量用完
	if err := e.exec(ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '32 days',
		current_period_end = now() - interval '2 days' WHERE id = ?`, old.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `DELETE FROM quota_balances WHERE subscription_id = ? AND metric = 'traffic.bytes'`, old.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `INSERT INTO quota_balances (subscription_id, metric, period, period_start, period_end, limit_value, consumed)
		VALUES (?, 'traffic.bytes', 'cycle', now() - interval '32 days', now() - interval '2 days', 1000, 1000)`, old.ID); err != nil {
		t.Fatal(err)
	}

	needsPlan := func() bool {
		t.Helper()
		q, err := e.svc.Quote(asUser(ctx, user), QuoteInput{Action: QuoteNode, NodeProductID: &prod.ID})
		if err != nil || len(q.Quotes) != 1 || q.Quotes[0].PreviousEnd == nil {
			t.Fatalf("续费报价 %+v %v", q, err)
		}
		return q.Quotes[0].RenewalNeedsPlan
	}
	if !needsPlan() {
		t.Fatal("原来那份到期且用完、名下没有正在用的：报价应提示先续套餐")
	}
	// 只到期、流量还有剩的照常能用，不提示
	if err := e.exec(ctx, `UPDATE quota_balances SET consumed = 10 WHERE subscription_id = ?`, old.ID); err != nil {
		t.Fatal(err)
	}
	if needsPlan() {
		t.Fatal("到期但流量还有剩的不该提示")
	}
	if err := e.exec(ctx, `UPDATE quota_balances SET consumed = 1000 WHERE subscription_id = ?`, old.ID); err != nil {
		t.Fatal(err)
	}

	// 又开了一份正在用的：不提示；续费付款后改绑过去
	live := e.provision(t, ctx, user, planID, versionID, planPrice, 3000)
	if needsPlan() {
		t.Fatal("名下有正在用的那份时不该提示")
	}
	c2, err := e.svc.CreateNodeOrder(asUser(ctx, user), NodeOrderInput{PriceID: price})
	if err != nil {
		t.Fatal(err)
	}
	if !ackOK(e.payAndNotify(t, ctx, user, c2.OrderID, "epay-node-rb", "ref-rb-2")) {
		t.Fatal("续费回调未确认")
	}
	if got := boundTo(); got != live.ID {
		t.Fatalf("续费后应改绑到正在用的那份 %s，实际 %s", live.ID, got)
	}
	var audits int
	if err := e.row(ctx, `SELECT count(*) FROM audit_events WHERE action = 'node.grant_rebind_renewal' AND resource_id = ?
		AND data->>'from_subscription_id' = ? AND data->>'to_subscription_id' = ?`, user, old.ID.String(), live.ID.String()).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("改绑审计 %d 条（%v），应为 1", audits, err)
	}
	// 节点在新那份上照常用：名单里这份订阅带着这个节点
	mine, err := e.subs.MyNodeGrants(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) == 0 || mine[0].SubscriptionID == nil || *mine[0].SubscriptionID != live.ID || mine[0].State != "active" {
		t.Fatalf("我的独立节点 %+v", mine)
	}
	serving, err := e.subs.ServingSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range serving {
		if s.ID == live.ID && !s.GrantOnly {
			found = true
		}
	}
	if !found {
		t.Fatal("改绑去的那份应在名单里")
	}
}
