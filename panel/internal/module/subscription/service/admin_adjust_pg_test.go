package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// fakeNotes 记下「调整」表单交给 identity 的备注。
type fakeNotes struct {
	calls int
	user  uuid.UUID
	note  *string
}

func (f *fakeNotes) AdminSetNote(_ context.Context, userID uuid.UUID, displayName, note *string) error {
	if displayName != nil {
		return errs.Invalid(map[string]string{"display_name": "不该改显示名"})
	}
	f.calls, f.user, f.note = f.calls+1, userID, note
	return nil
}

// 后台「调整」表单（用户 2026-11-10 定）：一次提交多项、一个事务；每项照单项入口写自己的审计，同值不写；
// 任一项失败整笔回滚；订阅套餐的流量是每期覆盖、一次性是总量上限；已用直接写主行；备注交给 identity。
func TestPGAdminAdjust(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	notes := &fakeNotes{}
	e.svc.UseAdminNotes(notes)
	user := newUser(t, e, ctx)
	admin := newUser(t, e, ctx)
	actx := adminCtx(ctx, admin)
	planID, v1 := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	sub := provision(t, e, ctx, user, planID, v1, "")
	audits := func(action string) int {
		return countRows(t, e, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?`, action, sub.ID)
	}

	if _, err := e.svc.AdminAdjust(userCtx(ctx, user), sub.ID, AdminAdjustment{UsedBytes: i64(1)}); errs.As(err).Code != errs.Forbidden {
		t.Fatalf("用户会话: %v", err)
	}
	if _, err := e.svc.AdminAdjust(actx, sub.ID, AdminAdjustment{}); errs.As(err).Fields["adjust"] == "" {
		t.Fatalf("空表单: %v", err)
	}
	if _, err := e.svc.AdminAdjust(actx, sub.ID, AdminAdjustment{UsedBytes: i64(-1)}); errs.As(err).Fields[AdjustUsed] == "" {
		t.Fatalf("已用为负: %v", err)
	}

	end := rollNow().Add(40 * 24 * time.Hour).UTC().Truncate(time.Second)
	note := "老用户"
	full := AdminAdjustment{
		Traffic:   &TrafficAdjust{Mode: TrafficLimit, Limit: i64(40 * gib)},
		UsedBytes: i64(5 * gib),
		PeriodEnd: &end,
		Speed:     &SpeedAdjust{Kbps: intp(1024)},
		Devices:   &DevicesAdjust{Limit: intp(3)},
		AdminNote: &note,
	}
	applied, err := e.svc.AdminAdjust(actx, sub.ID, full)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 6 {
		t.Fatalf("处理的项 %v", applied)
	}
	q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle)
	if q.Limit == nil || *q.Limit != 40*gib || q.Consumed != 5*gib {
		t.Fatalf("流量 %+v", q)
	}
	got, err := e.svc.Get(ctx, sub.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !got.PeriodEnd.Equal(end) || got.Overrides.Throttle == nil || *got.Overrides.Throttle != 1024 || got.DeviceLimit == nil || *got.DeviceLimit != 3 {
		t.Fatalf("订阅 %+v", got)
	}
	if notes.calls != 1 || notes.user != user || notes.note == nil || *notes.note != note {
		t.Fatalf("备注 %+v", notes)
	}
	want := map[string]int{
		ActionTrafficOverrideChanged: 1, ActionTrafficUsedSet: 1, ActionPeriodEndSet: 1,
		ActionSpeedOverrideChanged: 1, ActionDeviceLimitChanged: 1,
	}
	for a, n := range want {
		if c := audits(a); c != n {
			t.Fatalf("审计 %s = %d", a, c)
		}
	}
	if c := countRows(t, e, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ? AND (data->>'before')::bigint = 0 AND (data->>'after')::bigint = ?`,
		ActionTrafficUsedSet, sub.ID, 5*gib); c != 1 {
		t.Fatalf("已用审计的前后值 %d", c)
	}

	// 同一份表单再交一次：每项都同值，不多写审计
	if _, err := e.svc.AdminAdjust(actx, sub.ID, full); err != nil {
		t.Fatal(err)
	}
	for a, n := range want {
		if c := audits(a); c != n {
			t.Fatalf("同值再交后审计 %s = %d", a, c)
		}
	}

	// 单项入口的字段键收成表单键：流量 limit_bytes → traffic
	if _, err := e.svc.AdminAdjust(actx, sub.ID, AdminAdjustment{Traffic: &TrafficAdjust{Mode: TrafficLimit}}); errs.As(err).Fields[AdjustTraffic] == "" {
		t.Fatalf("流量缺值: %v", err)
	}

	// 换套餐：同类型的另一个套餐
	toPlan, toVersion := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(60 * gib)})
	e.exec(t, ctx, `UPDATE plans SET status = 'active', current_version_id = ? WHERE id = ?`, toVersion, toPlan)
	if _, err := e.svc.AdminAdjust(actx, sub.ID, AdminAdjustment{PlanID: &toPlan}); err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.Get(ctx, sub.ID, nil); err != nil || got.PlanID != toPlan {
		t.Fatalf("换套餐 %v %v", got.PlanID, err)
	}
	// 每期覆盖 40GiB 原样保留，本期上限不变
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); *q.Limit != 40*gib {
		t.Fatalf("换套餐后上限 %d", *q.Limit)
	}

	// 一次性套餐：流量改总量上限；跟随套餐不适用
	otPlan, otVersion := newOneTimePlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodTotal, i64(50 * gib)})
	ot := provisionOneTime(t, e, ctx, user, otPlan, otVersion, nil)
	if _, err := e.svc.AdminAdjust(actx, ot.ID, AdminAdjustment{Traffic: &TrafficAdjust{Mode: TrafficLimit, Limit: i64(80 * gib)}, UsedBytes: i64(gib)}); err != nil {
		t.Fatal(err)
	}
	if q := quotaOf(t, e, ctx, ot.ID, MetricTraffic, PeriodTotal); q.Limit == nil || *q.Limit != 80*gib || q.Consumed != gib {
		t.Fatalf("一次性 %+v", q)
	}
	if _, err := e.svc.AdminAdjust(actx, ot.ID, AdminAdjustment{Traffic: &TrafficAdjust{Mode: TrafficFollowPlan}}); errs.As(err).Fields[AdjustTraffic] == "" {
		t.Fatalf("一次性跟随套餐: %v", err)
	}
}

// 「调整」真提交（不挂测试事务，外层事务才真的回滚）：到期填成过去时，前面已执行的流量、已用两项一起撤回，审计也不留；字段错误标在表单键上。
func TestPGAdminAdjustRollback(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	user := newUser(t, e, ctx)
	actx := adminCtx(ctx, newUser(t, e, ctx))
	planID, v1 := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	sub := provision(t, e, ctx, user, planID, v1, "")

	past := rollNow().Add(-time.Hour)
	_, err := e.svc.AdminAdjust(actx, sub.ID, AdminAdjustment{Traffic: &TrafficAdjust{Mode: TrafficLimit, Limit: i64(50 * gib)}, UsedBytes: i64(3 * gib), PeriodEnd: &past})
	if errs.As(err).Fields[AdjustPeriodEnd] == "" {
		t.Fatalf("过去的到期: %v", err)
	}
	if q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle); q.Limit == nil || *q.Limit != 100*gib || q.Consumed != 0 {
		t.Fatalf("应整笔回滚 %+v", q)
	}
	if c := countRows(t, e, ctx, `SELECT count(*) FROM audit_events WHERE resource_id = ? AND action IN (?, ?)`, sub.ID, ActionTrafficOverrideChanged, ActionTrafficUsedSet); c != 0 {
		t.Fatalf("回滚后还留着审计 %d", c)
	}
}
