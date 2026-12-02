package service

// 独立节点授权单独计流量（00183，用户 2026-12-02 定）：买的时候按商品设每月限额、以付款时间为锚点；
// 这个节点上的流量只记在授权上、不扣套餐；用完只停这个节点；套餐流量用完而授权还有余量时仍放行（GrantOnly）；每月按锚点清零。

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// grantTrafficRow 读一条授权的流量列。
func grantTrafficRow(t *testing.T, e *env, ctx context.Context, nodeID, userID uuid.UUID) (limit *int64, used int64, end *time.Time) {
	t.Helper()
	if err := e.row(ctx, `SELECT traffic_limit, traffic_used, traffic_period_end FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`,
		nodeID, userID).Scan(&limit, &used, &end); err != nil {
		t.Fatal(err)
	}
	return limit, used, end
}

func TestGrantTrafficChargePG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100)})
	u := newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	node := grantNode(t, e, ctx, gn, "metered")
	other := uuid.New()

	paid := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	order := newOrder(t, e, ctx, u, "new", nil)
	limit := int64(1000)
	if err := e.svc.ApplyNodePurchase(ctx, NodePurchase{UserID: u, NodeID: node, OrderID: order, OrderNo: "T-G1", Interval: "month", IntervalCount: 1,
		PaidAt: paid, SubscriptionID: &sub.ID, TrafficBytes: &limit}); err != nil {
		t.Fatal(err)
	}
	gl, used, end := grantTrafficRow(t, e, ctx, node, u)
	if gl == nil || *gl != 1000 || used != 0 || end == nil || !end.Equal(paid.AddDate(0, 1, 0)) {
		t.Fatalf("购买应设限额 1000、本期到付款时间 + 1 月：%v %d %v", gl, used, end)
	}

	// 节点上的流量只记授权，套餐不动
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 600})
	if _, used, _ = grantTrafficRow(t, e, ctx, node, u); used != 600 {
		t.Fatalf("授权已用应 600，得 %d", used)
	}
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 0 {
		t.Fatalf("套餐不该扣，得 %d", q.Consumed)
	}
	// 越过限额的这一批整批记在授权上；之后节点停
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 600})
	if _, used, _ = grantTrafficRow(t, e, ctx, node, u); used != 1200 {
		t.Fatalf("授权已用应 1200，得 %d", used)
	}
	if ids, _ := e.svc.ActiveGrantNodeIDs(ctx, sub.ID, time.Now()); len(ids) != 0 {
		t.Fatalf("用完的授权不该再下发：%v", ids)
	}
	// 用完之后这个节点再来的流量（名单生效前的尾巴）记回套餐，别的节点照常记套餐
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 30}, TrafficCharge{UID: sub.NodeUID, NodeID: other, Bytes: 20})
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 50 {
		t.Fatalf("套餐应记 50，得 %d", q.Consumed)
	}
	mine, err := e.svc.MyNodeGrants(ctx, u)
	if err != nil || len(mine) != 1 || mine[0].State != MyNodeGrantPaused || mine[0].Traffic == nil || mine[0].Traffic.Used != 1200 {
		t.Fatalf("用完应显示暂停与用量：%+v %v", mine, err)
	}

	// 到了清零时间：已用归零、推到下一期、推名单纪元
	e.exec(t, ctx, `UPDATE node_grants SET traffic_period_end = now() - interval '1 second' WHERE node_id = ? AND user_id = ?`, node, u)
	marks := gn.marks
	if n, err := e.svc.RollGrantTraffic(ctx); err != nil || n < 1 {
		t.Fatalf("清零 %d %v", n, err)
	}
	_, used, end = grantTrafficRow(t, e, ctx, node, u)
	if used != 0 || end == nil || !end.After(time.Now()) || gn.marks != marks+1 {
		t.Fatalf("清零后已用 0、本期在以后、推纪元：%d %v %d", used, end, gn.marks-marks)
	}
	if ids, _ := e.svc.ActiveGrantNodeIDs(ctx, sub.ID, time.Now()); !slices.Equal(ids, []uuid.UUID{node}) {
		t.Fatalf("清零后应恢复下发：%v", ids)
	}

	// 续费：限额同步成商品此刻的值，已用不清
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 10})
	order2 := newOrder(t, e, ctx, u, "new", nil)
	bigger := int64(5000)
	if err := e.svc.ApplyNodePurchase(ctx, NodePurchase{UserID: u, NodeID: node, OrderID: order2, OrderNo: "T-G2", Interval: "month", IntervalCount: 1,
		PaidAt: time.Now().UTC(), TrafficBytes: &bigger}); err != nil {
		t.Fatal(err)
	}
	if gl, used, _ = grantTrafficRow(t, e, ctx, node, u); gl == nil || *gl != 5000 || used != 10 {
		t.Fatalf("续费应只改限额：%v %d", gl, used)
	}
}

// TestGrantTrafficServesWhenPlanExhaustedPG：套餐流量用完但授权还有余量：订阅以 GrantOnly 进名单；
// 授权用完后订阅移出名单；不限额的授权（后台送的）在套餐用完时照旧不放行。
func TestGrantTrafficServesWhenPlanExhaustedPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100)})
	u := newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	node := grantNode(t, e, ctx, gn, "metered")
	admin := adminCtx(ctx, newUser(t, e, ctx))
	find := func() (ServingSubscription, bool) {
		rows, err := e.svc.ServingSubscriptions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.ID == sub.ID {
				return r, true
			}
		}
		return ServingSubscription{}, false
	}
	// 后台送的不限额授权：套餐用完就不在名单
	g, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: u})
	if err != nil {
		t.Fatal(err)
	}
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: uuid.New(), Bytes: 150})
	if _, ok := find(); ok {
		t.Fatal("套餐用完、只有不限额授权，不应在名单")
	}
	// 换成带限额、还有余量的：GrantOnly
	e.exec(t, ctx, `UPDATE node_grants SET traffic_limit = 1000, traffic_used = 0, traffic_anchor = now(), traffic_period_end = now() + interval '1 month' WHERE id = ?`, g.ID)
	if r, ok := find(); !ok || !r.GrantOnly {
		t.Fatalf("套餐用完、授权有余量应以 GrantOnly 在名单：%+v %v", r, ok)
	}
	mine, err := e.svc.MyNodeGrants(ctx, u)
	if err != nil || len(mine) != 1 || mine[0].State != MyNodeGrantActive {
		t.Fatalf("套餐用完不影响带限额的节点：%+v %v", mine, err)
	}
	e.exec(t, ctx, `UPDATE node_grants SET traffic_used = 1000 WHERE id = ?`, g.ID)
	if _, ok := find(); ok {
		t.Fatal("授权也用完了，不应在名单")
	}
}

func TestNextGrantTrafficEnd(t *testing.T) {
	anchor := time.Date(2026, 1, 15, 8, 30, 0, 0, time.UTC)
	cases := []struct {
		now, want time.Time
	}{
		{anchor, time.Date(2026, 2, 15, 8, 30, 0, 0, time.UTC)},
		{time.Date(2026, 2, 15, 8, 29, 0, 0, time.UTC), time.Date(2026, 2, 15, 8, 30, 0, 0, time.UTC)},
		{time.Date(2026, 2, 15, 8, 30, 0, 0, time.UTC), time.Date(2026, 3, 15, 8, 30, 0, 0, time.UTC)},
		{time.Date(2027, 6, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 6, 15, 8, 30, 0, 0, time.UTC)},
		{time.Date(2027, 6, 20, 0, 0, 0, 0, time.UTC), time.Date(2027, 7, 15, 8, 30, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		if got := nextGrantTrafficEnd(anchor, c.now); !got.Equal(c.want) {
			t.Errorf("now=%v 得 %v 期望 %v", c.now, got, c.want)
		}
	}
	// 月末锚点每次从锚点加 k 个月（与计费周期同口径），不逐期累加漂移
	end := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)
	if got := nextGrantTrafficEnd(end, time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)); !got.Equal(end.AddDate(0, 3, 0)) {
		t.Errorf("月末锚点得 %v", got)
	}
}
