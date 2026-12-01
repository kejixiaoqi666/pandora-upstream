package service

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// TestNodePurchaseRebindServesNewSubPG：节点购买履约改放之后，线路、名单、扣量三处都落到实际放进的那份（C3 补审）。
// 原来那份续费窗口已关、冻住的流量用完（关窗本身不算用不上，第 97 项；用完才算），续费履约改放到正在用的那份：
//   - 线路：ActiveGrantNodeIDs（拉取拼线路读它）原来那份没有这个节点，新那份有；
//   - 名单：节点上的授权只指向新那份（ActiveGrantsByNodes），新那份以生效中（非 GrantOnly）的 UID 在名单；原来那份不在；
//   - 扣量：按新那份的 UID 送一笔流量，新那份配额恰好增加这么多，原来那份不变。
func TestNodePurchaseRebindServesNewSubPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	u := newUser(t, e, ctx)
	admin := adminCtx(ctx, newUser(t, e, ctx))
	old := provision(t, e, ctx, u, plan, ver, "old")
	live := provision(t, e, ctx, u, plan, ver, "live")
	n := grantNode(t, e, ctx, gn, "rebind-node")
	sellNode(t, e, ctx, n, plan)
	exp := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
	if _, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: n, UserID: u, SubscriptionID: &old.ID, ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	// 原来那份过期 40 天、续费窗口已关，冻住的那一期用完
	e.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '70 days',
		current_period_end = now() - interval '40 days', renewal_closed_at = now() - interval '10 days' WHERE id = ?`, old.ID)
	e.exec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '70 days', period_end = now() - interval '40 days'
		WHERE subscription_id = ?`, old.ID)
	setConsumed(t, e, ctx, old.ID, MetricTraffic, PeriodCycle, 100*gib)
	servingNow := func() map[uuid.UUID]ServingSubscription {
		t.Helper()
		list, err := e.svc.ServingSubscriptions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return servingByID(list)
	}
	if _, ok := servingNow()[old.ID]; ok {
		t.Fatal("冻住的流量用完的那份不该以 grant_only 留在名单")
	}

	marks := gn.marks
	ap, _, err := e.svc.ApplyNodePurchase(ctx, NodePurchase{
		UserID: u, NodeID: n, OrderID: newOrder(t, e, ctx, u, "new", nil), OrderNo: "T-RB-SERVE",
		Interval: "month", IntervalCount: 1, PaidAt: time.Now().UTC().Truncate(time.Second), SubscriptionID: &old.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	moved := ap.SubscriptionID
	if moved == nil || *moved != live.ID {
		t.Fatalf("应回报授权实际放着的那份（改放到的正在用的那份）%s，得 %v", live.ID, moved)
	}
	if gn.marks <= marks {
		t.Fatal("改放后应推名单纪元")
	}

	now := time.Now()
	oldLines, err := e.svc.ActiveGrantNodeIDs(ctx, old.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	liveLines, err := e.svc.ActiveGrantNodeIDs(ctx, live.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(oldLines) != 0 || !slices.Equal(liveLines, []uuid.UUID{n}) {
		t.Fatalf("线路：原来那份 %v（应为空），新那份 %v（应只有这个节点）", oldLines, liveLines)
	}
	byNode, err := e.svc.ActiveGrantsByNodes(ctx, []uuid.UUID{n}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(byNode[n], []uuid.UUID{live.ID}) {
		t.Fatalf("节点上的授权应只指向新那份：%v", byNode[n])
	}
	uidLive, _, _ := subNodeFields(t, e, ctx, live.ID)
	serving := servingNow()
	if r, ok := serving[live.ID]; !ok || r.GrantOnly || r.NodeUID != uidLive {
		t.Fatalf("名单里新那份应以生效中的 UID %d 在：%+v %v", uidLive, r, ok)
	}
	if _, ok := serving[old.ID]; ok {
		t.Fatal("原来那份不该在名单")
	}

	consumed := func(sub uuid.UUID) int64 {
		t.Helper()
		var c int64
		if err := e.row(ctx, `SELECT consumed FROM quota_balances WHERE subscription_id = ? AND metric = ? AND period = ?`,
			sub, MetricTraffic, PeriodCycle).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	liveBefore, oldBefore := consumed(live.ID), consumed(old.ID)
	got := chargeOK(t, e, ctx, TrafficCharge{UID: uidLive, Bytes: 3 * gib})
	if got[uidLive] != live.ID {
		t.Fatalf("扣量应落到新那份：%v", got)
	}
	if d := consumed(live.ID) - liveBefore; d != 3*gib {
		t.Fatalf("新那份配额应恰好增加 3 GiB，得 %d", d)
	}
	if consumed(old.ID) != oldBefore {
		t.Fatal("原来那份的配额不该变")
	}
}

// waitLockWait 等到库里有一个会话在等行锁（并发用例确定地排出交错用），5 秒内没等到就失败。
func waitLockWait(t *testing.T, e *env, ctx context.Context) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var n int
		if err := e.row(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			return
		}
	}
	t.Fatal("5 秒内没有会话停在行锁上")
}

// expireExhausted 让一份订阅过期两天（过了滚动宽限），冻住的最后一期流量用完。
func expireExhausted(t *testing.T, e *env, ctx context.Context, sub uuid.UUID) {
	t.Helper()
	e.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '32 days',
		current_period_end = now() - interval '2 days' WHERE id = ?`, sub)
	e.exec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '32 days', period_end = now() - interval '2 days',
		consumed = limit_value WHERE subscription_id = ?`, sub)
}

// TestNodePurchaseRecheckRebindTargetAfterLockPG：改放目标锁住之后要按锁后的行重核资格（C3 补审）：候选 B 在履约等它的锁时
// 换成了不能放这个节点的套餐，履约不该再改放到它。用一个手动事务确定地排出交错：先锁住 B，等履约停在 B 的锁上，
// 再把 B 换到别的套餐、提交。改前锁后只核 StateLive，B 仍生效就改放过去。
func TestNodePurchaseRecheckRebindTargetAfterLockPG(t *testing.T) {
	e, _, gn := newGrantEnv(t)
	ctx := context.Background() // 并发要真提交
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	otherPlan, otherVer := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	u := newUser(t, e, ctx)
	actx := adminCtx(ctx, newUser(t, e, ctx))
	a := provision(t, e, ctx, u, plan, ver, "a")
	b := provision(t, e, ctx, u, plan, ver, "b")
	n := grantNode(t, e, ctx, gn, "recheck-node")
	sellNode(t, e, ctx, n, plan) // 节点只能放进 plan 的订阅
	exp := time.Now().Add(72 * time.Hour)
	if _, err := e.svc.CreateNodeGrant(actx, NodeGrantInput{NodeID: n, UserID: u, SubscriptionID: &a.ID, ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	expireExhausted(t, e, ctx, a.ID)

	held, release := make(chan struct{}), make(chan struct{})
	changed := make(chan error, 1)
	go func() {
		changed <- e.svc.tx.Do(ctx, func(ctx context.Context) error {
			err := e.rawExec(ctx, `SELECT 1 FROM subscriptions WHERE id = ? FOR NO KEY UPDATE`, b.ID)
			close(held)
			if err != nil {
				return err
			}
			<-release
			return e.rawExec(ctx, `UPDATE subscriptions SET plan_id = ?, plan_version_id = ? WHERE id = ?`, otherPlan, otherVer, b.ID)
		})
	}()
	<-held
	type result struct {
		moved *uuid.UUID
		err   error
	}
	applied := make(chan result, 1)
	go func() {
		ap, _, err := e.svc.ApplyNodePurchase(ctx, NodePurchase{
			UserID: u, NodeID: n, OrderID: newOrder(t, e, ctx, u, "new", nil), OrderNo: "T-RECHECK",
			Interval: "month", IntervalCount: 1, PaidAt: time.Now().UTC().Truncate(time.Second), SubscriptionID: &a.ID,
		})
		applied <- result{ap.SubscriptionID, err}
	}()
	waitLockWait(t, e, ctx)
	close(release)
	if err := <-changed; err != nil {
		t.Fatalf("换套餐的事务：%v", err)
	}
	r := <-applied
	if r.err != nil {
		t.Fatalf("履约：%v", r.err)
	}
	var bound uuid.UUID
	if err := e.row(ctx, `SELECT subscription_id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, n, u).Scan(&bound); err != nil {
		t.Fatal(err)
	}
	if r.moved == nil || *r.moved != a.ID || bound != a.ID {
		t.Fatalf("B 已换成不能放这个节点的套餐，不该改放过去：返回 %v 放在 %s（a=%s b=%s）", r.moved, bound, a.ID, b.ID)
	}
}

// TestLegacyNodePurchaseRedirectsPG：00143 之前下的单（订单上没记选哪份）续上过期未翻状态的旧授权，旧授权放的那份
// 过期且冻住的流量用完时，新授权改放到正在用的那份并写审计（C3 补审）。改前拿改放目标去比旧授权放的那份，
// 对不上就不放，新授权落成没放进任何一份。
func TestLegacyNodePurchaseRedirectsPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	u := newUser(t, e, ctx)
	actx := adminCtx(ctx, newUser(t, e, ctx))
	a := provision(t, e, ctx, u, plan, ver, "a")
	b := provision(t, e, ctx, u, plan, ver, "b")
	n := grantNode(t, e, ctx, gn, "legacy-node")
	sellNode(t, e, ctx, n, plan)
	exp := time.Now().Add(72 * time.Hour)
	g, err := e.svc.CreateNodeGrant(actx, NodeGrantInput{NodeID: n, UserID: u, SubscriptionID: &a.ID, ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}
	// 旧授权已到期、周期任务还没翻状态；它放的那份过期且用完
	e.exec(t, ctx, `UPDATE node_grants SET expires_at = now() - interval '1 hour' WHERE id = ?`, g.ID)
	expireExhausted(t, e, ctx, a.ID)

	ap, _, err := e.svc.ApplyNodePurchase(ctx, NodePurchase{
		UserID: u, NodeID: n, OrderID: newOrder(t, e, ctx, u, "new", nil), OrderNo: "T-LEGACY",
		Interval: "month", IntervalCount: 1, PaidAt: time.Now().UTC().Truncate(time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	moved := ap.SubscriptionID
	var bound *uuid.UUID
	if err := e.row(ctx, `SELECT subscription_id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, n, u).Scan(&bound); err != nil {
		t.Fatal(err)
	}
	if moved == nil || *moved != b.ID || bound == nil || *bound != b.ID {
		t.Fatalf("遗留单应改放到正在用的那份 %s：moved=%v 放在 %v", b.ID, moved, bound)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM audit_events WHERE action = 'node.grant_rebind_purchase' AND resource_id = ?
		AND data->>'from_subscription_id' = ? AND data->>'to_subscription_id' = ?`, u, a.ID.String(), b.ID.String()); n != 1 {
		t.Fatalf("改放审计 %d 条，应为 1", n)
	}
}
