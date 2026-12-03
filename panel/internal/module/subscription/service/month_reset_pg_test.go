package service

import (
	"errors"
	"testing"
	"time"

	"github.com/shopspring/decimal"
)

// 按月重置的订阅套餐（plans.traffic_reset = month）：流量配额主行是 month 行，订阅本身仍按计费周期（这里是年付）。

func yearly() PriceSnapshot {
	return PriceSnapshot{Amount: decimal.RequireFromString("100.00"), Interval: "year", IntervalCount: 1}
}

// TestMonthResetProvisionPG 年付 + 每月重置：只有一条 month 流量行，周期末是一个月后、订阅到期是一年后；
// 用户端摘要、用量与「下次重置」都认这条 month 行为主行。
func TestMonthResetProvisionPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, versionID := newMonthResetPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodMonth, i64(100 * gib)})
	sub, err := e.svc.Provision(ctx, Provision{
		UserID: user, PlanID: planID, PlanVersionID: versionID,
		Price: yearly(), Actor: Actor{Kind: ActorSystem},
	})
	if err != nil {
		t.Fatalf("开通: %v", err)
	}
	if got, want := sub.PeriodEnd, sub.PeriodStart.AddDate(1, 0, 0); !got.Equal(want) {
		t.Fatalf("订阅到期应是一年后：%v want %v", got, want)
	}

	q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodMonth)
	if q.PeriodEnd == nil || !q.PeriodEnd.Equal(q.PeriodStart.AddDate(0, 1, 0)) {
		t.Fatalf("month 行周期末应是一个月后：%+v", q)
	}
	if q.Limit == nil || *q.Limit != 100*gib {
		t.Fatalf("上限 100 GiB：%v", q.Limit)
	}
	assertNoQuota(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle)

	mine, err := e.svc.MySubscriptions(userCtx(ctx, user))
	if err != nil {
		t.Fatal(err)
	}
	if len(mine.Subscriptions) != 1 {
		t.Fatalf("订阅数 %d", len(mine.Subscriptions))
	}
	got := mine.Subscriptions[0]
	if got.TrafficLimit == nil || *got.TrafficLimit != 100*gib {
		t.Fatalf("摘要的流量上限应取 month 行（不是不限）：%v", got.TrafficLimit)
	}
	if got.Usage.TrafficBytes == nil || *got.Usage.TrafficBytes != 100*gib {
		t.Fatalf("用量里的流量上限：%v", got.Usage.TrafficBytes)
	}
	if got.NextResetAt == nil || !got.NextResetAt.Equal(*q.PeriodEnd) {
		t.Fatalf("下次重置应是 month 行的周期末：%v want %v", got.NextResetAt, q.PeriodEnd)
	}
}

// TestMonthResetRollRefreshesLimitAndVersionPG month 行滚进新月：已用与送的量清零、上限按套餐当前版本刷新、订阅切到当前版本，
// 日志记 cycle_roll；订阅自己的到期时间不动。
func TestMonthResetRollRefreshesLimitAndVersionPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, v1 := newMonthResetPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodMonth, i64(100 * gib)})
	sub, err := e.svc.Provision(ctx, Provision{
		UserID: user, PlanID: planID, PlanVersionID: v1, Price: yearly(), Actor: Actor{Kind: ActorSystem},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := rollNow()
	e.exec(t, ctx, `UPDATE quota_balances SET bonus_value = ? WHERE subscription_id = ? AND period = ?`, 10*gib, sub.ID, PeriodMonth)
	setConsumed(t, e, ctx, sub.ID, MetricTraffic, PeriodMonth, 50*gib)
	v2 := newVersion(t, e, ctx, planID, 2, quotaSpec{MetricTraffic, PeriodMonth, i64(200 * gib)})

	oldEnd := now.Add(-time.Hour)
	subStart := oldEnd.AddDate(0, -1, 0)
	subEnd := subStart.AddDate(1, 0, 0)
	rollSetSub(t, e, ctx, sub.ID, StatusActive, subStart, subEnd)
	rollSetQuota(t, e, ctx, sub.ID, PeriodMonth, subStart, oldEnd)

	st, err := e.svc.RollQuotas(ctx)
	if err != nil {
		t.Fatalf("RollQuotas: %v", err)
	}
	if st.Switched < 1 {
		t.Fatalf("月行滚动应带动切版本，Switched=%d", st.Switched)
	}
	got, err := e.svc.Get(ctx, sub.ID, &user)
	if err != nil {
		t.Fatal(err)
	}
	if got.PlanVersionID != v2 {
		t.Fatalf("plan_version_id=%s want %s", got.PlanVersionID, v2)
	}
	if !got.PeriodEnd.Equal(subEnd) {
		t.Fatalf("订阅到期不应被月行滚动改动：%v want %v", got.PeriodEnd, subEnd)
	}
	q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodMonth)
	rollAssertQuota(t, "month 主行", q, oldEnd, oldEnd.AddDate(0, 1, 0), 0)
	if q.Bonus != 0 {
		t.Fatalf("送的量应清零：%+v", q)
	}
	if q.Limit == nil || *q.Limit != 200*gib {
		t.Fatalf("上限应刷新为 200 GiB，得 %v", q.Limit)
	}
	if logs := rollResetLogs(t, e, ctx, sub.ID, ResetCycleRoll); len(logs) != 1 || logs[0] != 50*gib {
		t.Fatalf("应写一条 cycle_roll 日志（清零前 50 GiB）：%v", logs)
	}
}

// TestMonthResetRollSameVersionKeepsLimitPG 套餐当前版本没变：滚动只清零，版本与上限不动。
func TestMonthResetRollSameVersionKeepsLimitPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, v1 := newMonthResetPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodMonth, i64(100 * gib)})
	sub, err := e.svc.Provision(ctx, Provision{
		UserID: user, PlanID: planID, PlanVersionID: v1, Price: yearly(), Actor: Actor{Kind: ActorSystem},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := rollNow()
	setConsumed(t, e, ctx, sub.ID, MetricTraffic, PeriodMonth, 33*gib)
	oldEnd := now.Add(-time.Hour)
	subStart := oldEnd.AddDate(0, -1, 0)
	rollSetSub(t, e, ctx, sub.ID, StatusActive, subStart, subStart.AddDate(1, 0, 0))
	rollSetQuota(t, e, ctx, sub.ID, PeriodMonth, subStart, oldEnd)

	if _, err := e.svc.RollQuotas(ctx); err != nil {
		t.Fatalf("RollQuotas: %v", err)
	}
	got, err := e.svc.Get(ctx, sub.ID, &user)
	if err != nil {
		t.Fatal(err)
	}
	if got.PlanVersionID != v1 {
		t.Fatalf("版本不应变：%s", got.PlanVersionID)
	}
	q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodMonth)
	if q.Consumed != 0 || q.Limit == nil || *q.Limit != 100*gib {
		t.Fatalf("应清零且上限保持 100 GiB：%+v", q)
	}
}

// TestMonthRowOnCyclePlanDoesNotFollowVersionPG 对照：普通（cycle）套餐上额外挂的流量 month 行仍是独立窗口，
// 滚动时不刷新上限、不带动切版本——只有选了按月重置的套餐才把月行当主行。
func TestMonthRowOnCyclePlanDoesNotFollowVersionPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, v1 := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodMonth, i64(50 * gib)})
	sub := provision(t, e, ctx, user, planID, v1, "")
	now := rollNow()
	newVersion(t, e, ctx, planID, 2, quotaSpec{MetricTraffic, PeriodMonth, i64(999 * gib)})

	oldEnd := now.Add(-time.Hour)
	subStart := oldEnd.AddDate(0, -1, 0)
	rollSetSub(t, e, ctx, sub.ID, StatusActive, subStart, subStart.AddDate(1, 0, 0))
	rollSetQuota(t, e, ctx, sub.ID, PeriodMonth, subStart, oldEnd)

	if _, err := e.svc.RollQuotas(ctx); err != nil {
		t.Fatalf("RollQuotas: %v", err)
	}
	got, err := e.svc.Get(ctx, sub.ID, &user)
	if err != nil {
		t.Fatal(err)
	}
	if got.PlanVersionID != v1 {
		t.Fatalf("cycle 套餐上的月行不应带动切版本：%s", got.PlanVersionID)
	}
	q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodMonth)
	if q.Limit == nil || *q.Limit != 50*gib {
		t.Fatalf("上限不应被刷新：%v", q.Limit)
	}
}

// TestMonthResetBonusAndResetsUsedPG 送流量加在 month 行，本月已结束还没滚时拒绝；已付费重置次数从本月起点数起。
func TestMonthResetBonusAndResetsUsedPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, v1 := newMonthResetPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodMonth, i64(100 * gib)})
	sub, err := e.svc.Provision(ctx, Provision{
		UserID: user, PlanID: planID, PlanVersionID: v1, Price: yearly(), Actor: Actor{Kind: ActorSystem},
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := e.svc.GrantBonus(ctx, BonusGrant{SubscriptionID: sub.ID, Bytes: 5 * gib, Source: BonusGiftCard})
	if err != nil || got != 5*gib {
		t.Fatalf("GrantBonus: %d %v", got, err)
	}
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodMonth); q.Bonus != 5*gib {
		t.Fatalf("应加在 month 行：%+v", q)
	}

	// 本月已结束、还没滚：送进去会被滚动清零，拒绝
	e.exec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '32 days', period_end = now() - interval '1 minute'
		WHERE subscription_id = ? AND period = 'month'`, sub.ID)
	if _, err := e.svc.GrantBonus(ctx, BonusGrant{SubscriptionID: sub.ID, Bytes: gib, Source: BonusGiftCard}); !errors.Is(err, ErrBonusPeriodSwitching) {
		t.Fatalf("月行已结束应回 ErrBonusPeriodSwitching，得 %v", err)
	}

	// 付费重置次数：只数本月起点之后的 order 日志
	e.exec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '10 days', period_end = now() + interval '20 days'
		WHERE subscription_id = ? AND period = 'month'`, sub.ID)
	e.exec(t, ctx, `INSERT INTO traffic_reset_logs (subscription_id, user_id, metric, reason, consumed_before, consumed_after, note, created_at)
		VALUES (?, ?, ?, 'order', 1, 0, 'ORDER-OLD', now() - interval '15 days')`, sub.ID, user, MetricTraffic)
	e.exec(t, ctx, `INSERT INTO traffic_reset_logs (subscription_id, user_id, metric, reason, consumed_before, consumed_after, note, created_at)
		VALUES (?, ?, ?, 'order', 2, 0, 'ORDER-NEW', now() - interval '2 days')`, sub.ID, user, MetricTraffic)
	used, err := e.svc.ResetsUsed(ctx, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if used != 1 {
		t.Fatalf("上个月的重置不算，应只数本月 1 次，得 %d", used)
	}
}
