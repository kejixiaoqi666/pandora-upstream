package service

// 独立节点授权单独计流量（00183，用户 2026-12-02 定「给独立节点套餐单独做流量计费吧有套餐就能买，100G的」「按照购买日清零」）：
// 买的时候按商品设每月限额、以付款时间为锚点；这个节点上的流量只记在授权上、不扣套餐；用完只停这个节点；
// 套餐流量用完或套餐到期而授权还有余量时仍放行（grant_only）；每月按锚点清零；续费、后台延长不动已用与清零日。
// 数值故意不对称（限额 1000、套餐 700、各笔 600 / 250 / 450 / 30），算错方向会对不上。参考朋友版 a7186e31b 的同名用例改写。

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

// grantTrafficOfRow 读一条授权的流量列。
func grantTrafficOfRow(t *testing.T, e *env, ctx context.Context, id uuid.UUID) (limit *int64, used int64, end *time.Time) {
	t.Helper()
	if err := e.row(ctx, `SELECT traffic_limit, traffic_used, traffic_period_end FROM node_grants WHERE id = ?`, id).Scan(&limit, &used, &end); err != nil {
		t.Fatal(err)
	}
	return limit, used, end
}

// buyMetered 履约一次带限额的节点购买（新买或续费），返回授权 id。
func buyMetered(t *testing.T, e *env, ctx context.Context, u, node uuid.UUID, sub *uuid.UUID, paid time.Time, interval string, limit *int64) uuid.UUID {
	t.Helper()
	ap, did, err := e.svc.ApplyNodePurchase(ctx, NodePurchase{
		UserID: u, NodeID: node, OrderID: newOrder(t, e, ctx, u, "new", nil), OrderNo: "T-GT-" + randHex(6),
		Interval: interval, IntervalCount: 1, PaidAt: paid, SubscriptionID: sub, TrafficBytes: limit,
	})
	if err != nil || !did {
		t.Fatalf("履约 %v %v", did, err)
	}
	return ap.GrantID
}

func servingOf(t *testing.T, e *env, ctx context.Context, id uuid.UUID) (ServingSubscription, bool) {
	t.Helper()
	list, err := e.svc.ServingSubscriptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, ok := servingByID(list)[id]
	return r, ok
}

// TestGrantTrafficChargePG：节点上的流量只记授权、不扣套餐也不进套餐的按日用量；别的节点照常扣套餐；越过限额的那一批整笔记授权；
// 用完只停这个节点（线路、名单按节点并入都没有它），订阅本身照常服务；节点不在套餐池里时，用满之后这个节点再来的哪儿都不扣。
// 改前（没有 chargeGrants）600 + 450 都扣在套餐上，套餐 700 被用完、整份订阅停；GPT 审查 c54f6d4b 致命 1 之前尾量 30 记回套餐（280）。
func TestGrantTrafficChargePG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(700)})
	u := newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	node := grantNode(t, e, ctx, gn, "metered")
	other := uuid.New()

	paid := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	limit := int64(1000)
	gid := buyMetered(t, e, ctx, u, node, &sub.ID, paid, "month", &limit)
	gl, used, end := grantTrafficOfRow(t, e, ctx, gid)
	if gl == nil || *gl != 1000 || used != 0 || end == nil || !end.Equal(paid.AddDate(0, 1, 0)) {
		t.Fatalf("购买应设限额 1000、本期到付款时间 + 1 月：%v %d %v", gl, used, end)
	}

	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 600}, TrafficCharge{UID: sub.NodeUID, NodeID: other, Bytes: 250})
	if _, used, _ = grantTrafficOfRow(t, e, ctx, gid); used != 600 {
		t.Fatalf("授权已用应 600，得 %d", used)
	}
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 250 {
		t.Fatalf("套餐只该扣别的节点的 250，得 %d", q.Consumed)
	}
	if n := chargeUsageTotal(t, e, ctx, sub.ID); n != 250 {
		t.Fatalf("套餐按日用量只该有 250，得 %d", n)
	}

	// 越过限额：这一批 450 整笔记授权（1050），套餐不动（提交后通知名单见 TestGrantTrafficNotifiesPG）
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 450})
	if _, used, _ = grantTrafficOfRow(t, e, ctx, gid); used != 1050 {
		t.Fatalf("授权已用应 1050，得 %d", used)
	}
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 250 {
		t.Fatalf("越过限额的那一批也不扣套餐，得 %d", q.Consumed)
	}

	// 只停这个节点：线路与按节点并入的名单都没有它，订阅本身仍按套餐服务（不是 grant_only）
	if ids, _ := e.svc.ActiveGrantNodeIDs(ctx, sub.ID, time.Now()); len(ids) != 0 {
		t.Fatalf("用完的授权不该再下发：%v", ids)
	}
	if byNode, err := e.svc.ActiveGrantsByNodes(ctx, []uuid.UUID{node}, time.Now()); err != nil || len(byNode[node]) != 0 {
		t.Fatalf("用完的授权不该并进名单：%v %v", byNode, err)
	}
	if r, ok := servingOf(t, e, ctx, sub.ID); !ok || r.GrantOnly {
		t.Fatalf("套餐还有余量，订阅应照常服务：%+v %v", r, ok)
	}

	// 用满之后这个节点再来的 30（名单摘掉前的尾巴）：节点不在套餐池里，哪儿都不扣，套餐仍是 250（改前记回套餐成了 280）
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 30})
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 250 {
		t.Fatalf("节点不在套餐池里，用满后的尾量不该扣套餐：应 250，得 %d", q.Consumed)
	}
	if _, used, _ = grantTrafficOfRow(t, e, ctx, gid); used != 1050 {
		t.Fatalf("用满后授权不再加，得 %d", used)
	}
	// 0 字节、没有订阅的 uid：什么都不动
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 0}, TrafficCharge{UID: 987654321, NodeID: node, Bytes: 77})
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 250 {
		t.Fatalf("0 字节与没有订阅的不该扣，得 %d", q.Consumed)
	}

	mine, err := e.svc.MyNodeGrants(ctx, u)
	if err != nil || len(mine) != 1 || mine[0].State != MyNodeGrantPaused || mine[0].Traffic == nil ||
		mine[0].Traffic.Used != 1050 || mine[0].Traffic.Limit != 1000 || !mine[0].Traffic.ResetAt.Equal(paid.AddDate(0, 1, 0)) {
		t.Fatalf("用完应显示暂停、用量与清零日：%+v %v", mine, err)
	}
}

// TestGrantTrafficTailInPlanPoolPG：节点也在这份订阅的套餐池里时，授权用满后这个节点再来的流量经套餐连上，扣套餐（不白用）；
// 授权还有余量时照旧整笔记授权、不问池。数值不对称：限额 1000、套餐 700，各笔 1200 / 40 / 90。
func TestGrantTrafficTailInPlanPoolPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(700)})
	u := newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	node := grantNode(t, e, ctx, gn, "pooled")
	gn.inPool = map[uuid.UUID]bool{node: true}
	limit := int64(1000)
	gid := buyMetered(t, e, ctx, u, node, &sub.ID, time.Now().UTC().Add(-time.Hour), "month", &limit)

	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 1200})
	if _, used, _ := grantTrafficOfRow(t, e, ctx, gid); used != 1200 {
		t.Fatalf("越过限额的那一批整笔记授权：应 1200，得 %d", used)
	}
	if gn.poolAsks != 0 {
		t.Fatalf("授权还有余量时不该问套餐池，问了 %d 次", gn.poolAsks)
	}
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 40}, TrafficCharge{UID: sub.NodeUID, NodeID: uuid.New(), Bytes: 90})
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 130 {
		t.Fatalf("节点在套餐池里，用满后的 40 扣套餐、加别的节点 90：应 130，得 %d", q.Consumed)
	}
	if _, used, _ := grantTrafficOfRow(t, e, ctx, gid); used != 1200 {
		t.Fatalf("用满后授权不再加，得 %d", used)
	}
}

// TestGrantTrafficTailAfterGrantEndsPG：带限额的授权到期或收回后迟到的尾量（节点断线后补发），节点不在套餐池里：
// 到期不到 72 小时（grantTailWindow）的不扣套餐，收回的同样；窗口外的照旧记套餐（同没有授权，节点也不会再放行这个人）。
// 改前（只看有余量的有效授权）三笔都扣套餐：55 + 25 + 33 + 90 = 203，应 90 + 33 = 123。
func TestGrantTrafficTailAfterGrantEndsPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(700)})
	u := newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	expired := grantNode(t, e, ctx, gn, "expired")
	revoked := grantNode(t, e, ctx, gn, "revoked")
	old := grantNode(t, e, ctx, gn, "old")
	admin := adminCtx(ctx, newUser(t, e, ctx))
	limit := int64(1000)
	now := time.Now().UTC()
	gExp := buyMetered(t, e, ctx, u, expired, &sub.ID, now.Add(-time.Hour), "month", &limit)
	gRev := buyMetered(t, e, ctx, u, revoked, &sub.ID, now.Add(-time.Hour), "month", &limit)
	gOld := buyMetered(t, e, ctx, u, old, &sub.ID, now.Add(-time.Hour), "month", &limit)
	// 到期 47 小时（到期巡检已翻状态）；收回；到期 4 天前（窗口外）
	e.exec(t, ctx, `UPDATE node_grants SET status = 'expired', expires_at = ?, updated_at = ? WHERE id = ?`, now.Add(-47*time.Hour), now.Add(-47*time.Hour), gExp)
	if err := e.svc.RevokeNodeGrant(admin, gRev); err != nil {
		t.Fatal(err)
	}
	e.exec(t, ctx, `UPDATE node_grants SET status = 'expired', expires_at = ?, updated_at = ? WHERE id = ?`, now.Add(-96*time.Hour), now.Add(-96*time.Hour), gOld)

	chargeOK(t, e, ctx,
		TrafficCharge{UID: sub.NodeUID, NodeID: expired, Bytes: 55},
		TrafficCharge{UID: sub.NodeUID, NodeID: revoked, Bytes: 25},
		TrafficCharge{UID: sub.NodeUID, NodeID: old, Bytes: 33},
		TrafficCharge{UID: sub.NodeUID, NodeID: uuid.New(), Bytes: 90})
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 123 {
		t.Fatalf("到期、收回后窗口内的尾量（节点不在池里）不扣，窗口外的 33 与别的节点 90 照扣：应 123，得 %d", q.Consumed)
	}
	for _, id := range []uuid.UUID{gExp, gRev, gOld} {
		if _, used, _ := grantTrafficOfRow(t, e, ctx, id); used != 0 {
			t.Fatalf("结束的授权不该再记流量，%v 得 %d", id, used)
		}
	}
	// 同一节点也在套餐池里时，到期后的尾量照扣套餐
	gn.inPool = map[uuid.UUID]bool{expired: true}
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: expired, Bytes: 17})
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 140 {
		t.Fatalf("节点在套餐池里，到期后的尾量扣套餐：应 140，得 %d", q.Consumed)
	}
}

// TestGrantTrafficUnmeteredChargesPlanPG：不限额的授权（后台手工授权、老数据）流量照旧扣套餐，节点不在池里也扣；
// 同一节点上先前有一条已到期的带限额授权、现在换成不限额的，也按不限额的扣套餐（不当成尾量丢掉）。
func TestGrantTrafficUnmeteredChargesPlanPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(700)})
	u := newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	free := grantNode(t, e, ctx, gn, "admin-free")
	swapped := grantNode(t, e, ctx, gn, "swapped")
	admin := adminCtx(ctx, newUser(t, e, ctx))
	limit := int64(1000)
	now := time.Now().UTC()
	gOld := buyMetered(t, e, ctx, u, swapped, &sub.ID, now.Add(-time.Hour), "month", &limit)
	e.exec(t, ctx, `UPDATE node_grants SET status = 'expired', expires_at = ?, updated_at = ? WHERE id = ?`, now.Add(-2*time.Hour), now.Add(-2*time.Hour), gOld)
	for _, n := range []uuid.UUID{free, swapped} {
		if _, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: n, UserID: u, SubscriptionID: &sub.ID}); err != nil {
			t.Fatal(err)
		}
	}
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: free, Bytes: 65}, TrafficCharge{UID: sub.NodeUID, NodeID: swapped, Bytes: 19})
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 84 {
		t.Fatalf("不限额授权的流量照旧扣套餐：应 84，得 %d", q.Consumed)
	}
}

// TestGrantTrafficServesWhenPlanExhaustedPG：套餐流量用完（一次性套餐也一样能买、能用）而带限额的授权还有余量：订阅以 grant_only 进名单，
// 只放行这个带限额的节点；同一份上后台送的不限额授权流量记在套餐上，跟着套餐停（改前 ActiveGrantsByNodes 不看流量，它会跟着放行）；
// 带限额的也用完后订阅移出名单。
func TestGrantTrafficServesWhenPlanExhaustedPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newOneTimePlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodTotal, i64(700)})
	u := newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	metered := grantNode(t, e, ctx, gn, "metered")
	free := grantNode(t, e, ctx, gn, "admin-free")
	admin := adminCtx(ctx, newUser(t, e, ctx))

	limit := int64(1000)
	gid := buyMetered(t, e, ctx, u, metered, &sub.ID, time.Now().UTC().Add(-time.Hour), "month", &limit)
	if _, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: free, UserID: u, SubscriptionID: &sub.ID}); err != nil {
		t.Fatal(err)
	}
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: uuid.New(), Bytes: 700})
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodTotal); q.Consumed != 700 {
		t.Fatalf("一次性套餐应用完：%d", q.Consumed)
	}

	if r, ok := servingOf(t, e, ctx, sub.ID); !ok || !r.GrantOnly {
		t.Fatalf("套餐用完、带限额的授权有余量：应以 grant_only 在名单：%+v %v", r, ok)
	}
	byNode, err := e.svc.ActiveGrantsByNodes(ctx, []uuid.UUID{metered, free}, time.Now())
	if err != nil || !slices.Equal(byNode[metered], []uuid.UUID{sub.ID}) || len(byNode[free]) != 0 {
		t.Fatalf("只放行带限额的节点，不限额的跟着套餐停：%v %v", byNode, err)
	}
	mine, err := e.svc.MyNodeGrants(ctx, u)
	if err != nil || len(mine) != 2 {
		t.Fatalf("我的独立节点 %+v %v", mine, err)
	}
	for _, m := range mine {
		want := MyNodeGrantPaused
		if m.ID == gid {
			want = MyNodeGrantActive
		}
		if m.State != want {
			t.Fatalf("%s 应为 %s：%+v", m.NodeName, want, m)
		}
	}
	// 带限额的那个节点上继续用：记授权，套餐不再加
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: metered, Bytes: 999})
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodTotal); q.Consumed != 700 {
		t.Fatalf("套餐不该再加：%d", q.Consumed)
	}
	if _, ok := servingOf(t, e, ctx, sub.ID); !ok {
		t.Fatal("差 1 字节用满，仍应在名单")
	}
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: metered, Bytes: 1})
	if _, ok := servingOf(t, e, ctx, sub.ID); ok {
		t.Fatal("带限额的也用完了，不应在名单")
	}

	// 套餐到期（过期后冻住的那一期也用完）而授权清零后：仍以 grant_only 回到名单
	e.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '32 days',
		current_period_end = now() - interval '2 days' WHERE id = ?`, sub.ID)
	e.exec(t, ctx, `UPDATE node_grants SET traffic_used = 0 WHERE id = ?`, gid)
	if r, ok := servingOf(t, e, ctx, sub.ID); !ok || !r.GrantOnly {
		t.Fatalf("套餐到期、授权有余量：应以 grant_only 在名单：%+v %v", r, ok)
	}
}

// TestGrantTrafficNotifiesPG 用真实提交（名单通知在提交后发）：刚用满限额通知一次，之后再来不通知；清零前用满的清零时通知
// （节点恢复），没用满的清零不通知。
func TestGrantTrafficNotifiesPG(t *testing.T) {
	e := newEnv(t)
	gn := &fakeGrantNodes{names: map[uuid.UUID]string{}, deleted: map[uuid.UUID]string{}}
	e.svc.UseGrantNodes(gn)
	ctx := context.Background()
	sub := chargeSub(t, e, ctx, PeriodCycle, i64(700))
	node := grantNode(t, e, ctx, gn, "notify")
	limit := int64(1000)
	gid := buyMetered(t, e, ctx, sub.UserID, node, &sub.ID, time.Now().UTC().Add(-time.Hour), "month", &limit)
	base := e.roster.count(sub.ID)
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 600})
	if n := e.roster.count(sub.ID) - base; n != 0 {
		t.Fatalf("还有余量不该通知，得 %d", n)
	}
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 450})
	if n := e.roster.count(sub.ID) - base; n != 1 {
		t.Fatalf("刚用满应通知 1 次，得 %d", n)
	}
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 30}) // 用满后的尾量（节点不在套餐池里，不扣）
	if n := e.roster.count(sub.ID) - base; n != 1 {
		t.Fatalf("已用满不再通知，得 %d", n)
	}
	e.exec(t, ctx, `UPDATE node_grants SET traffic_period_end = now() - interval '1 second' WHERE id = ?`, gid)
	if n, err := e.svc.RollGrantTraffic(ctx); err != nil || n != 1 {
		t.Fatalf("清零 %d %v", n, err)
	}
	if n := e.roster.count(sub.ID) - base; n != 2 {
		t.Fatalf("清零前用满的清零应通知（恢复），得 %d", n-1)
	}
	e.exec(t, ctx, `UPDATE node_grants SET traffic_used = 400, traffic_period_end = now() - interval '1 second' WHERE id = ?`, gid)
	if n, err := e.svc.RollGrantTraffic(ctx); err != nil || n != 1 {
		t.Fatalf("清零 %d %v", n, err)
	}
	if n := e.roster.count(sub.ID) - base; n != 2 {
		t.Fatalf("没用满的清零不通知，得 %d", n)
	}
}

// TestGrantTrafficRollMonthEndPG：1 月 31 日买的按锚点 + k 个月清零（AddDate，与套餐计费周期同口径：3/3、3/31、5/1、5/31 …），
// 每次从锚点算、不逐期漂移；还没到清零时间的不动；任务停了几个月只清一次、直接推到下一个边界。
func TestGrantTrafficRollMonthEndPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(700)})
	u := newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	node := grantNode(t, e, ctx, gn, "jan31")
	anchor := time.Date(2026, 1, 31, 10, 0, 0, 0, time.UTC)
	limit := int64(1000)
	// 按年买，授权到 2027-01-31 才到期，清零与到期互不干扰
	gid := buyMetered(t, e, ctx, u, node, &sub.ID, anchor, "year", &limit)
	if _, _, end := grantTrafficOfRow(t, e, ctx, gid); end == nil || !end.Equal(time.Date(2026, 3, 3, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("1/31 买的第一期到 3/3 10:00（AddDate），得 %v", end)
	}
	origNow := e.svc.now
	t.Cleanup(func() { e.svc.now = origNow })
	at := func(s string) {
		tm, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		e.svc.now = func() time.Time { return tm }
	}
	roll := func(wantN int, wantEnd string, wantUsed int64) {
		t.Helper()
		n, err := e.svc.RollGrantTraffic(ctx)
		if err != nil || n != wantN {
			t.Fatalf("清零 %d 条 %v，期望 %d", n, err, wantN)
		}
		_, used, end := grantTrafficOfRow(t, e, ctx, gid)
		if want, _ := time.Parse(time.RFC3339, wantEnd); end == nil || !end.Equal(want) || used != wantUsed {
			t.Fatalf("本期到 %v、已用 %d，期望 %s、%d", end, used, wantEnd, wantUsed)
		}
	}

	e.exec(t, ctx, `UPDATE node_grants SET traffic_used = 1200 WHERE id = ?`, gid)
	at("2026-03-03T09:59:59Z")
	roll(0, "2026-03-03T10:00:00Z", 1200) // 差一秒不清
	at("2026-03-03T10:00:00Z")
	roll(1, "2026-03-31T10:00:00Z", 0) // 锚点 + 2 个月，不是 3/3 + 1 个月 = 4/3
	e.exec(t, ctx, `UPDATE node_grants SET traffic_used = 400 WHERE id = ?`, gid)
	at("2026-03-31T10:00:01Z")
	roll(1, "2026-05-01T10:00:00Z", 0) // 锚点 + 3 个月 = 4/31 → 5/1
	at("2026-08-15T00:00:00Z")         // 任务停了几个月：只清一次，推到锚点 + 7 个月
	roll(1, "2026-08-31T10:00:00Z", 0)
	roll(0, "2026-08-31T10:00:00Z", 0)
}

// TestGrantTrafficRenewInterleavePG：续费、后台延长与清零交错。续费（原来就限额）只同步限额，已用、锚点、本期结束都不动；
// 续费后到点照样按原锚点清零；清零后再续费不会再清一次；授权已过期再买是新的一条，从这次付款重新锚定、已用从 0 起；
// 原来不限的续费改成限额从付款时间起锚定；商品改成不限后续费清掉限额。后台改到期不动流量。
func TestGrantTrafficRenewInterleavePG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(700)})
	u := newUser(t, e, ctx)
	sub := provision(t, e, ctx, u, plan, ver, "")
	node := grantNode(t, e, ctx, gn, "renew")
	admin := adminCtx(ctx, newUser(t, e, ctx))
	paid := time.Now().UTC().Add(-20 * 24 * time.Hour).Truncate(time.Second)
	limit := int64(1000)
	gid := buyMetered(t, e, ctx, u, node, &sub.ID, paid, "month", &limit)
	firstEnd := paid.AddDate(0, 1, 0)
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 900})

	// 本期里续费：限额改成 3000，已用 900 与清零日不动
	bigger := int64(3000)
	if id := buyMetered(t, e, ctx, u, node, &sub.ID, time.Now().UTC(), "month", &bigger); id != gid {
		t.Fatalf("续费应是同一条授权")
	}
	if gl, used, end := grantTrafficOfRow(t, e, ctx, gid); gl == nil || *gl != 3000 || used != 900 || end == nil || !end.Equal(firstEnd) {
		t.Fatalf("续费只改限额：%v %d %v", gl, used, end)
	}
	// 后台延长到期：流量列不动
	far := time.Now().UTC().Add(200 * 24 * time.Hour).Truncate(time.Second)
	if _, err := e.svc.UpdateNodeGrant(admin, gid, NodeGrantPatch{ExpiresAt: &far}); err != nil {
		t.Fatal(err)
	}
	if gl, used, end := grantTrafficOfRow(t, e, ctx, gid); *gl != 3000 || used != 900 || !end.Equal(firstEnd) {
		t.Fatalf("后台延长不动流量：%v %d %v", *gl, used, end)
	}
	// 到点清零：按原锚点推到第二期
	origNow := e.svc.now
	t.Cleanup(func() { e.svc.now = origNow })
	e.svc.now = func() time.Time { return firstEnd.Add(time.Second) }
	if n, err := e.svc.RollGrantTraffic(ctx); err != nil || n != 1 {
		t.Fatalf("清零 %d %v", n, err)
	}
	e.svc.now = origNow
	if _, used, end := grantTrafficOfRow(t, e, ctx, gid); used != 0 || !end.Equal(paid.AddDate(0, 2, 0)) {
		t.Fatalf("清零后已用 0、到锚点 + 2 月：%d %v", used, end)
	}
	// 清零后再用 40、再续费：已用仍是 40
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 40})
	buyMetered(t, e, ctx, u, node, &sub.ID, time.Now().UTC(), "month", &bigger)
	if _, used, _ := grantTrafficOfRow(t, e, ctx, gid); used != 40 {
		t.Fatalf("清零后续费不再清：%d", used)
	}
	// 商品改成不限：续费清掉限额，之后的流量记回套餐
	buyMetered(t, e, ctx, u, node, &sub.ID, time.Now().UTC(), "month", nil)
	if gl, used, end := grantTrafficOfRow(t, e, ctx, gid); gl != nil || used != 0 || end != nil {
		t.Fatalf("商品不限后续费应清掉限额：%v %d %v", gl, used, end)
	}
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 55})
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Consumed != 55 {
		t.Fatalf("不限的授权流量记在套餐上：%d", q.Consumed)
	}
	// 原来不限、现在限：从这次付款锚定新开一期
	repaid := time.Now().UTC().Truncate(time.Second)
	buyMetered(t, e, ctx, u, node, &sub.ID, repaid, "month", &limit)
	if gl, used, end := grantTrafficOfRow(t, e, ctx, gid); gl == nil || *gl != 1000 || used != 0 || !end.Equal(repaid.AddDate(0, 1, 0)) {
		t.Fatalf("不限改限额应从付款时间锚定：%v %d %v", gl, used, end)
	}
	chargeOK(t, e, ctx, TrafficCharge{UID: sub.NodeUID, NodeID: node, Bytes: 333})

	// 授权已过期（周期任务还没翻状态）再买：旧的收口、留着它的已用，新的一条从这次付款锚定、已用 0
	e.exec(t, ctx, `UPDATE node_grants SET expires_at = now() - interval '1 minute' WHERE id = ?`, gid)
	again := time.Now().UTC().Truncate(time.Second)
	nid := buyMetered(t, e, ctx, u, node, &sub.ID, again, "month", &limit)
	if nid == gid {
		t.Fatal("过期后再买应是新的一条授权")
	}
	if _, used, _ := grantTrafficOfRow(t, e, ctx, gid); used != 333 {
		t.Fatalf("旧授权留着已用：%d", used)
	}
	if gl, used, end := grantTrafficOfRow(t, e, ctx, nid); *gl != 1000 || used != 0 || !end.Equal(again.AddDate(0, 1, 0)) {
		t.Fatalf("新授权从这次付款锚定：%v %d %v", *gl, used, end)
	}
}

// TestGrantTrafficConcurrentPG 用真实提交：两份订阅各有一条带限额的授权与套餐配额，两种到达顺序并发记账（同时落在授权与套餐上），
// 同时清零任务在跑（ga 已到清零时间，SKIP LOCKED）：不死锁、不报错；没到清零的授权与两份套餐一字节不差，
// 到点的那条只少了清零前记的整笔（3 的倍数），清零只发生一次。
func TestGrantTrafficConcurrentPG(t *testing.T) {
	e := newEnv(t)
	gn := &fakeGrantNodes{names: map[uuid.UUID]string{}, deleted: map[uuid.UUID]string{}}
	e.svc.UseGrantNodes(gn)
	ctx := context.Background()
	a := chargeSub(t, e, ctx, PeriodCycle, i64(100*gib))
	b := chargeSub(t, e, ctx, PeriodCycle, i64(100*gib))
	na, nb := grantNode(t, e, ctx, gn, "ca"), grantNode(t, e, ctx, gn, "cb")
	limit := int64(100 * gib)
	paid := time.Now().UTC().Add(-time.Hour)
	ga := buyMetered(t, e, ctx, a.UserID, na, &a.ID, paid, "month", &limit)
	gb := buyMetered(t, e, ctx, b.UserID, nb, &b.ID, paid, "month", &limit)
	e.exec(t, ctx, `UPDATE node_grants SET traffic_period_end = now() - interval '1 second' WHERE id = ?`, ga)

	const workers = 20
	start := make(chan struct{})
	errCh := make(chan error, workers+1)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			charges := []TrafficCharge{
				{UID: a.NodeUID, NodeID: na, Bytes: 3}, {UID: a.NodeUID, NodeID: nb, Bytes: 5},
				{UID: b.NodeUID, NodeID: nb, Bytes: 7}, {UID: b.NodeUID, NodeID: na, Bytes: 11},
			}
			if i%2 == 1 {
				slices.Reverse(charges)
			}
			if _, err := e.svc.ChargeTraffic(ctx, charges); err != nil {
				errCh <- fmt.Errorf("第 %d 个: %w", i, err)
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for range 10 {
			if _, err := e.svc.RollGrantTraffic(ctx); err != nil {
				errCh <- fmt.Errorf("清零: %w", err)
				return
			}
		}
	}()
	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
	// 清零可能每次都被扣量锁着跳过：再补一轮，确保清过
	if _, err := e.svc.RollGrantTraffic(ctx); err != nil {
		t.Fatal(err)
	}
	if _, used, end := grantTrafficOfRow(t, e, ctx, ga); used%3 != 0 || used > 3*workers || !end.Equal(paid.UTC().Truncate(time.Microsecond).AddDate(0, 1, 0)) {
		t.Fatalf("到点的授权：已用 %d 应是 3 的倍数且不超过 %d，本期应推到锚点 + 1 月：%v", used, 3*workers, end)
	}
	if _, used, _ := grantTrafficOfRow(t, e, ctx, gb); used != 7*workers {
		t.Fatalf("授权已用应 %d，得 %d", 7*workers, used)
	}
	for _, c := range []struct {
		sub uuid.UUID
		q   int64
	}{{a.ID, 5 * workers}, {b.ID, 11 * workers}} {
		if q := quotaOf(t, e, ctx, c.sub, MetricTraffic, PeriodCycle); q.Consumed != c.q {
			t.Fatalf("套餐应 %d，得 %d", c.q, q.Consumed)
		}
	}
}
