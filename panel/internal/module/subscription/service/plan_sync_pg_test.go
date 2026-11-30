package service

// 套餐保存勾「同时更新老用户」（SyncPlanVersion）的真库测试。

import (
	"testing"
)

// TestSyncPlanVersionPG 订阅套餐的在用订阅当场切到新版本：流量上限按新版本，已用量与送的量保留，
// 有流量覆盖的按覆盖；已在新版本上的不算；一次性套餐返回 0、老用户不动。
func TestSyncPlanVersionPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	planID, v1 := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	a := provision(t, e, ctx, newUser(t, e, ctx), planID, v1, "")
	b := provision(t, e, ctx, newUser(t, e, ctx), planID, v1, "")

	e.exec(t, ctx, `UPDATE quota_balances SET bonus_value = ? WHERE subscription_id = ? AND metric = ? AND period = ?`,
		10*gib, a.ID, MetricTraffic, PeriodCycle)
	setConsumed(t, e, ctx, a.ID, MetricTraffic, PeriodCycle, 50*gib)
	// b 有长期流量覆盖 300 GiB
	e.exec(t, ctx, `UPDATE subscriptions SET traffic_limit_override = ? WHERE id = ?`, 300*gib, b.ID)
	e.exec(t, ctx, `UPDATE quota_balances SET limit_value = ? WHERE subscription_id = ? AND metric = ? AND period = ?`,
		300*gib, b.ID, MetricTraffic, PeriodCycle)

	v2 := newVersion(t, e, ctx, planID, 2, quotaSpec{MetricTraffic, PeriodCycle, i64(200 * gib)})
	n, err := e.svc.SyncPlanVersion(ctx, planID, v2)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("应切 2 份，得 %d", n)
	}
	for _, id := range []any{a.ID, b.ID} {
		var ver string
		if err := e.row(ctx, `SELECT plan_version_id::text FROM subscriptions WHERE id = ?`, id).Scan(&ver); err != nil || ver != v2.String() {
			t.Fatalf("版本没切：%s err=%v", ver, err)
		}
	}
	qa := quotaOf(t, e, ctx, a.ID, MetricTraffic, PeriodCycle)
	if qa.Limit == nil || *qa.Limit != 200*gib || qa.Consumed != 50*gib || qa.Bonus != 10*gib {
		t.Fatalf("a 应上限 200G、已用与送的量保留：%+v", qa)
	}
	qb := quotaOf(t, e, ctx, b.ID, MetricTraffic, PeriodCycle)
	if qb.Limit == nil || *qb.Limit != 300*gib {
		t.Fatalf("b 的覆盖应保留：%+v", qb)
	}
	// 再同步一次：都已在新版本上，不再切
	if n, err := e.svc.SyncPlanVersion(ctx, planID, v2); err != nil || n != 0 {
		t.Fatalf("重复同步应为 0：n=%d err=%v", n, err)
	}

	// 新版本不限流量：主行上限变 nil
	v3 := newVersion(t, e, ctx, planID, 3)
	if _, err := e.svc.SyncPlanVersion(ctx, planID, v3); err != nil {
		t.Fatal(err)
	}
	if q := quotaOf(t, e, ctx, a.ID, MetricTraffic, PeriodCycle); q.Limit != nil || q.Consumed != 50*gib {
		t.Fatalf("不限流量的版本应把上限置空：%+v", q)
	}

	// 一次性套餐：返回 0，老用户版本不动
	oneID, o1 := newOneTimePlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodTotal, i64(100 * gib)})
	c := provisionOneTime(t, e, ctx, newUser(t, e, ctx), oneID, o1, nil)
	o2 := newVersion(t, e, ctx, oneID, 2, quotaSpec{MetricTraffic, PeriodTotal, i64(200 * gib)})
	if n, err := e.svc.SyncPlanVersion(ctx, oneID, o2); err != nil || n != 0 {
		t.Fatalf("一次性套餐不该同步：n=%d err=%v", n, err)
	}
	if q := quotaOf(t, e, ctx, c.ID, MetricTraffic, PeriodTotal); q.Limit == nil || *q.Limit != 100*gib {
		t.Fatalf("一次性老用户不该动：%+v", q)
	}
}
