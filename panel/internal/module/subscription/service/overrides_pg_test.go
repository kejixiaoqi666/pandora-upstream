package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 后台长期覆盖（迁移 00135）：每期流量覆盖当场改本期上限、新周期滚动照它写（不跟套餐新版本）、清除回到锁定版本的定义；
// 限速覆盖进节点名单；同值不写审计；一次性套餐不能设每期流量；取值越界 422。
func TestPGSubscriptionOverrides(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	admin := newUser(t, e, ctx)
	actx := adminCtx(ctx, admin)
	planID, _ := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	var v1 uuid.UUID
	if err := e.row(ctx, `SELECT id FROM plan_versions WHERE plan_id = ?`, planID).Scan(&v1); err != nil {
		t.Fatal(err)
	}
	sub := provision(t, e, ctx, user, planID, v1, "")
	audits := func(action string) int {
		return countRows(t, e, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?`, action, sub.ID)
	}

	// 用户会话不能调；取值校验在碰库之前
	if err := e.svc.AdminSetTrafficOverride(userCtx(ctx, user), sub.ID, TrafficLimit, i64(gib)); errs.As(err).Code != errs.Forbidden {
		t.Fatalf("用户会话: %v", err)
	}
	for _, c := range []struct {
		mode  string
		limit *int64
		field string
	}{{TrafficLimit, nil, "limit_bytes"}, {TrafficLimit, i64(maxQuotaLimitBytes + 1), "limit_bytes"}, {TrafficFollowPlan, i64(1), "limit_bytes"}, {"x", nil, "mode"}} {
		if err := e.svc.AdminSetTrafficOverride(actx, sub.ID, c.mode, c.limit); errs.As(err).Fields[c.field] == "" {
			t.Fatalf("%s %v: %v", c.mode, c.limit, err)
		}
	}
	if err := e.svc.AdminSetSpeedOverride(actx, sub.ID, intp(-1)); errs.As(err).Fields["throttle_kbps"] == "" {
		t.Fatalf("限速越界: %v", err)
	}

	// 设 30GiB：本期主行当场改
	if err := e.svc.AdminSetTrafficOverride(actx, sub.ID, TrafficLimit, i64(30*gib)); err != nil {
		t.Fatal(err)
	}
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Limit == nil || *q.Limit != 30*gib {
		t.Fatalf("本期上限 %v", q.Limit)
	}
	// 同值再设一次：不写第二条审计
	if err := e.svc.AdminSetTrafficOverride(actx, sub.ID, TrafficLimit, i64(30*gib)); err != nil {
		t.Fatal(err)
	}
	if n := audits(ActionTrafficOverrideChanged); n != 1 {
		t.Fatalf("流量覆盖审计 %d", n)
	}

	// 套餐出了 200GiB 的新版本，滚进新周期：版本照切，上限仍按覆盖 30GiB
	v2 := newVersion(t, e, ctx, planID, 2, quotaSpec{MetricTraffic, PeriodCycle, i64(200 * gib)})
	now := rollNow()
	oldEnd := now.Add(-time.Hour)
	rollSetSub(t, e, ctx, sub.ID, StatusActive, oldEnd.AddDate(0, -1, 0), oldEnd.AddDate(0, 1, 0))
	rollSetQuota(t, e, ctx, sub.ID, PeriodCycle, oldEnd.AddDate(0, -1, 0), oldEnd)
	if _, err := e.svc.RollQuotas(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.Get(ctx, sub.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.PlanVersionID != v2 {
		t.Fatalf("应切到新版本")
	}
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Limit == nil || *q.Limit != 30*gib || !q.PeriodStart.Equal(oldEnd) {
		t.Fatalf("滚动后上限应仍是覆盖 30GiB: %+v", q)
	}

	// 不限 → 本期上限为空；后台读到 unlimited、套餐值 200GiB
	if err := e.svc.AdminSetTrafficOverride(actx, sub.ID, TrafficUnlimited, nil); err != nil {
		t.Fatal(err)
	}
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Limit != nil {
		t.Fatalf("不限 %v", q.Limit)
	}
	subs, err := e.svc.AdminSubs(ctx, []uuid.UUID{user})
	if err != nil {
		t.Fatal(err)
	}
	as := subs[user].Subscriptions[0]
	if as.TrafficOverride != TrafficUnlimited || as.TrafficOverrideBytes != nil || as.PlanTrafficBytes == nil || *as.PlanTrafficBytes != 200*gib {
		t.Fatalf("后台读 %+v", as)
	}
	// 清除 → 回到锁定版本（已是 v2）的 200GiB
	if err := e.svc.AdminSetTrafficOverride(actx, sub.ID, TrafficFollowPlan, nil); err != nil {
		t.Fatal(err)
	}
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Limit == nil || *q.Limit != 200*gib {
		t.Fatalf("清除后 %v", q.Limit)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ? AND data->>'before' = 'unlimited' AND data->>'after' = 'plan'`,
		ActionTrafficOverrideChanged, sub.ID); n != 1 {
		t.Fatalf("清除的审计 %d", n)
	}

	// 限速：进名单；清除后名单里回到 nil
	serving := func() *int {
		rows, err := e.svc.ServingSubscriptions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.ID == sub.ID {
				return r.ThrottleOverride
			}
		}
		t.Fatal("名单里没有这一份")
		return nil
	}
	if err := e.svc.AdminSetSpeedOverride(actx, sub.ID, intp(2048)); err != nil {
		t.Fatal(err)
	}
	// 同值再设：不写审计
	if err := e.svc.AdminSetSpeedOverride(actx, sub.ID, intp(2048)); err != nil {
		t.Fatal(err)
	}
	if v := serving(); v == nil || *v != 2048 {
		t.Fatalf("名单限速 %v", v)
	}
	if s, err := e.svc.Get(ctx, sub.ID, nil); err != nil || s.Overrides.Throttle == nil || *s.Overrides.Throttle != 2048 {
		t.Fatalf("读覆盖 %+v %v", s.Overrides, err)
	}
	if err := e.svc.AdminSetSpeedOverride(actx, sub.ID, nil); err != nil {
		t.Fatal(err)
	}
	if v := serving(); v != nil {
		t.Fatalf("清除后名单限速 %v", *v)
	}
	if n := audits(ActionSpeedOverrideChanged); n != 2 {
		t.Fatalf("限速审计 %d", n)
	}

	// 一次性套餐：每期流量不给设，限速可以
	otPlan, otVersion := newOneTimePlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodTotal, i64(50 * gib)})
	ot := provisionOneTime(t, e, ctx, user, otPlan, otVersion, nil)
	if err := e.svc.AdminSetTrafficOverride(actx, ot.ID, TrafficLimit, i64(gib)); errs.As(err).Fields["mode"] == "" {
		t.Fatalf("一次性: %v", err)
	}
	if err := e.svc.AdminSetSpeedOverride(actx, ot.ID, intp(0)); err != nil {
		t.Fatal(err)
	}
}
