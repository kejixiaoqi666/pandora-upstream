package service

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 后台换套餐（用户 2026-11-10 定：选目标套餐即换，其余一律不变）：只换套餐与锁定版本（目标的当前版本），
// 到期、流量上限与已用、凭据不动；续费价格档换成目标套餐同周期的那一档；设备数原来跟随套餐、换过去会变时写成覆盖保持不变；
// 原因由系统生成写进审计，事件 plan_changed 记来源 admin。
func TestPGAdminChangePlan(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	admin := newUser(t, e, ctx)
	actx := adminCtx(ctx, admin)

	fromPlan, fromVersion := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	// 目标：同类型订阅套餐，当前版本 50GiB、5 台设备，有一档月付价
	toPlan, _ := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(50 * gib)})
	var toVersion, toPrice uuid.UUID
	if err := e.row(ctx, `INSERT INTO plan_versions (plan_id, version, max_devices) VALUES (?, 2, 5) RETURNING id`, toPlan).Scan(&toVersion); err != nil {
		t.Fatal(err)
	}
	e.exec(t, ctx, `INSERT INTO quota_definitions (plan_version_id, metric, period, limit_value) VALUES (?, ?, ?, ?)`, toVersion, MetricTraffic, PeriodCycle, 50*gib)
	e.exec(t, ctx, `UPDATE plan_versions SET status = 'published', frozen_at = now() WHERE id = ?`, toVersion)
	e.exec(t, ctx, `UPDATE plans SET status = 'active', current_version_id = ? WHERE id = ?`, toVersion, toPlan)
	if err := e.row(ctx, `INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count) VALUES (?, 'subscription', 30, 'year', 1) RETURNING id`, toPlan).Scan(&toPrice); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO prices (plan_id, plan_kind, unit_amount, billing_interval, interval_count) VALUES (?, 'subscription', 12, 'month', 1) RETURNING id`, toPlan).Scan(&toPrice); err != nil {
		t.Fatal(err)
	}
	var fromName, toName string
	if err := e.row(ctx, `SELECT (SELECT name FROM plans WHERE id = ?), (SELECT name FROM plans WHERE id = ?)`, fromPlan, toPlan).Scan(&fromName, &toName); err != nil {
		t.Fatal(err)
	}

	sub := provision(t, e, ctx, user, fromPlan, fromVersion, "")
	e.exec(t, ctx, `UPDATE quota_balances SET consumed = ? WHERE subscription_id = ? AND metric = ?`, 7*gib, sub.ID, MetricTraffic)
	before, err := e.svc.Get(ctx, sub.ID, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 用户会话不能调
	if _, err := e.svc.AdminChangePlan(userCtx(ctx, user), sub.ID, toPlan); errs.As(err).Code != errs.Forbidden {
		t.Fatalf("用户会话: %v", err)
	}

	res, err := e.svc.AdminChangePlan(actx, sub.ID, toPlan)
	if err != nil {
		t.Fatal(err)
	}
	if res.FromPlanID != fromPlan || res.ToPlanID != toPlan || res.ToVersionID != toVersion {
		t.Fatalf("结果 %+v", res)
	}
	if res.PriceID == nil || *res.PriceID != toPrice {
		t.Fatalf("续费价格档应换成目标套餐的月付档 %s，得到 %v", toPrice, res.PriceID)
	}
	if res.DeviceLimit == nil || *res.DeviceLimit != 3 {
		t.Fatalf("设备数应保持原来的 3 台（写成覆盖），得到 %v", res.DeviceLimit)
	}

	var planID, versionID uuid.UUID
	var priceID *uuid.UUID
	var devices *int
	if err := e.row(ctx, `SELECT plan_id, plan_version_id, price_id, device_limit FROM subscriptions WHERE id = ?`, sub.ID).
		Scan(&planID, &versionID, &priceID, &devices); err != nil {
		t.Fatal(err)
	}
	if planID != toPlan || versionID != toVersion || priceID == nil || *priceID != toPrice || devices == nil || *devices != 3 {
		t.Fatalf("库里 %s %s %v %v", planID, versionID, priceID, devices)
	}
	after, err := e.svc.Get(ctx, sub.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !after.PeriodEnd.Equal(before.PeriodEnd) || !after.PeriodStart.Equal(before.PeriodStart) || after.Status != before.Status {
		t.Fatalf("到期与状态应不变：%s→%s", before.PeriodEnd, after.PeriodEnd)
	}
	q := quotaOf(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle)
	if q.Limit == nil || *q.Limit != 100*gib || q.Consumed != 7*gib {
		t.Fatalf("流量上限与已用应不变：%+v", q)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?
		AND data->>'reason' = ? AND data->>'from_plan_id' = ? AND data->>'to_plan_id' = ?`,
		ActionPlanChangedByAdmin, sub.ID, "管理员调整：套餐 "+fromName+"→"+toName, fromPlan.String(), toPlan.String()); n != 1 {
		t.Fatalf("审计 %d", n)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscription_events WHERE subscription_id = ? AND event_type = ?
		AND payload->>'source' = 'admin' AND actor_id = ?`, sub.ID, EventPlanChanged, admin); n != 1 {
		t.Fatalf("事件 %d", n)
	}
	// 每期流量原来跟随套餐（100GiB），换过去是 50GiB：冻结成覆盖，下个周期起仍是 100GiB；两边都不限速，限速不写覆盖
	var tOver *int64
	var tUnl bool
	var sOver *int
	if err := e.row(ctx, `SELECT traffic_limit_override, traffic_unlimited_override, throttle_kbps_override FROM subscriptions WHERE id = ?`, sub.ID).
		Scan(&tOver, &tUnl, &sOver); err != nil {
		t.Fatal(err)
	}
	if tOver == nil || *tOver != 100*gib || tUnl || sOver != nil {
		t.Fatalf("冻结覆盖 %v %v %v", tOver, tUnl, sOver)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM traffic_reset_logs WHERE subscription_id = ?`, sub.ID); n != 0 {
		t.Fatalf("不该清流量，重置日志 %d", n)
	}

	// 再换成同一个：409
	if _, err := e.svc.AdminChangePlan(actx, sub.ID, toPlan); errs.As(err).Code != errs.Conflict {
		t.Fatalf("同一个套餐: %v", err)
	}
	// 跨类型：一次性套餐不行
	oneTime, oneTimeVersion := newOneTimePlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodTotal, i64(200 * gib)})
	e.exec(t, ctx, `UPDATE plans SET status = 'active', current_version_id = ? WHERE id = ?`, oneTimeVersion, oneTime)
	if _, err := e.svc.AdminChangePlan(actx, sub.ID, oneTime); errs.As(err).Code != errs.ValidationFailed || errs.As(err).Fields["plan_id"] == "" {
		t.Fatalf("跨类型: %v", err)
	}
	// 每月重置的订阅套餐也不行（配额行周期形状不同）
	monthPlan, monthVersion := newMonthResetPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodMonth, i64(80 * gib)})
	e.exec(t, ctx, `UPDATE plans SET status = 'active', current_version_id = ? WHERE id = ?`, monthVersion, monthPlan)
	if _, err := e.svc.AdminChangePlan(actx, sub.ID, monthPlan); errs.As(err).Code != errs.ValidationFailed {
		t.Fatalf("流量重置方式不同: %v", err)
	}
	// 不存在、没发布过版本的套餐
	if _, err := e.svc.AdminChangePlan(actx, sub.ID, uuid.New()); errs.As(err).Fields["plan_id"] == "" {
		t.Fatalf("不存在: %v", err)
	}
	draft, _ := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(gib)})
	if _, err := e.svc.AdminChangePlan(actx, sub.ID, draft); errs.As(err).Fields["plan_id"] == "" {
		t.Fatalf("没发布: %v", err)
	}

	// 已有设备数覆盖的照旧保留；目标没有同周期价格档时价格档置空
	sub2 := provision(t, e, ctx, user, fromPlan, fromVersion, "第二份")
	if err := e.svc.AdminSetDeviceLimit(actx, sub2.ID, intp(7)); err != nil {
		t.Fatal(err)
	}
	e.exec(t, ctx, `UPDATE prices SET status = 'archived', row_version = row_version + 1 WHERE id = ?`, toPrice)
	res2, err := e.svc.AdminChangePlan(actx, sub2.ID, toPlan)
	if err != nil {
		t.Fatal(err)
	}
	if res2.DeviceLimit == nil || *res2.DeviceLimit != 7 || res2.PriceID != nil {
		t.Fatalf("第二份 %+v", res2)
	}

	// 已停用的不能换
	e.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '90 days',
		current_period_end = now() - interval '40 days', renewal_closed_at = now() - interval '10 days' WHERE id = ?`, sub2.ID)
	// 目标本身合规（已发布、同类型），拒绝只因为这一份已停用
	e.exec(t, ctx, `UPDATE plans SET status = 'active', current_version_id = ? WHERE id = ?`, fromVersion, fromPlan)
	if _, err := e.svc.AdminChangePlan(actx, sub2.ID, fromPlan); errs.As(err).Code != errs.Conflict {
		t.Fatalf("已停用: %v", err)
	}

	// 目标套餐已删除（软删）：不能换过去（PR #79 审查应改 6）
	sub3 := provision(t, e, ctx, user, fromPlan, fromVersion, "第三份")
	e.exec(t, ctx, `UPDATE plans SET deleted_at = now(), visibility = 'hidden', recommended = false,
		allow_new_purchase = false, allow_renewal = false, allow_upgrade = false, row_version = row_version + 1 WHERE id = ?`, toPlan)
	if _, err := e.svc.AdminChangePlan(actx, sub3.ID, toPlan); errs.As(err) == nil || !strings.Contains(errs.As(err).Fields["plan_id"], "已删除") {
		t.Fatalf("换进已删除的套餐应 422，得 %v", err)
	}
}
