package app

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

type guardCoUseSampleOverride struct {
	guardCoUse
	counts []securitysvc.CoUseExitCount
}

func (g *guardCoUseSampleOverride) CleanExitCounts(_ context.Context, _ time.Time) ([]securitysvc.CoUseExitCount, error) {
	return append([]securitysvc.CoUseExitCount(nil), g.counts...), nil
}

// 验证真实 app + subscription + guardCoUse 适配器闭环：
// 1. 订阅在 5 分钟断连租约期间变为非 active（expired 未关续费窗），到期时通过不按状态过滤的 SubThrottleStates 仍把数据库中的 1 kbps 还原为原限速 80000 kbps；
// 2. 之后订阅恢复 active，真实 Get 读取到的是原限速而非 1 kbps；
// 3. 若订阅已进入终态停用（renewal_closed_at 非空 / StateEnded），RestoreThrottle 返回 ErrCoUseSubEnded，租约标「订阅已停用，未还原」。
func TestGuardCoUseNonActiveSubscriptionRestorePG(t *testing.T) {
	d := testkit.DB(t)
	_, rdb := testkit.Redis(t)
	r := &runtime{cfg: testConfig(t), log: zap.NewNop(), db: d, redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)

	ctx := testkit.TxCtx(t, d)
	conn := d.Conn(ctx)

	var adminID, userID, planID, verID uuid.UUID
	if err := conn.Raw(`INSERT INTO users (email) VALUES (?) RETURNING id`, "couse-app-admin-"+randHex(6)+"@example.test").Row().Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(`INSERT INTO users (email) VALUES (?) RETURNING id`, "couse-app-user-"+randHex(6)+"@example.test").Row().Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(`INSERT INTO plans (code, name, kind) VALUES (?, ?, 'subscription') RETURNING id`,
		"couse-"+randHex(8), "合用测试套餐").Row().Scan(&planID); err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(`INSERT INTO plan_versions (plan_id, version, max_devices) VALUES (?, 1, 2) RETURNING id`,
		planID).Row().Scan(&verID); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(`INSERT INTO quota_definitions (plan_version_id, metric, period, limit_value) VALUES (?, 'traffic.bytes', 'cycle', ?)`,
		verID, int64(100)<<30).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(`UPDATE plan_versions SET status = 'published', frozen_at = now() WHERE id = ?`, verID).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(`UPDATE plans SET status = 'active', current_version_id = ? WHERE id = ?`, verID, planID).Error; err != nil {
		t.Fatal(err)
	}

	mkSub := func(prevKbps int) uuid.UUID {
		var subID uuid.UUID
		if err := conn.Raw(`INSERT INTO subscriptions (user_id, plan_id, plan_version_id, status, current_period_start, current_period_end, snapshot_amount, snapshot_interval, snapshot_interval_count, device_limit, throttle_kbps_override)
			VALUES (?, ?, ?, 'active', now(), now() + interval '5 days', 10, 'month', 1, 2, ?) RETURNING id`,
			userID, planID, verID, prevKbps).Row().Scan(&subID); err != nil {
			t.Fatal(err)
		}
		return subID
	}

	subRevivable := mkSub(80000)
	subEnded := mkSub(80000)

	adapter := guardCoUse{
		sub:      svc.sub,
		node:     svc.node,
		usage:    svc.usage,
		settings: svc.settings,
		catalog:  svc.catalog,
		auth:     svc.auth,
	}
	wrapped := &guardCoUseSampleOverride{
		guardCoUse: adapter,
		counts: []securitysvc.CoUseExitCount{
			{SubscriptionID: subRevivable, CleanExits: 4},
			{SubscriptionID: subEnded, CleanExits: 4},
		},
	}
	svc.security.UseCoUseController(wrapped)

	adminCtx := authn.With(ctx, authn.Principal{UserID: adminID, SessionID: "s-couse-app", Audience: authn.AudienceAdmin})
	st, err := svc.security.GetSettings(adminCtx)
	if err != nil {
		t.Fatal(err)
	}
	st.CouseDisconnect = true
	st.CouseDisconnectMinutes = 5
	if _, err := svc.security.SaveSettings(adminCtx, st, "app层真库合用测试"); err != nil {
		t.Fatal(err)
	}

	// 连续两轮超限触发 1 kbps 写入真实 subscriptions 表
	if res, err := svc.security.EnforceCoUseDisconnects(adminCtx); err != nil || res.Disconnected != 0 {
		t.Fatalf("第 1 轮应仅进待观察：res=%+v err=%v", res, err)
	}
	if res, err := svc.security.EnforceCoUseDisconnects(adminCtx); err != nil || res.Disconnected != 2 {
		t.Fatalf("第 2 轮应断连 2 份订阅：res=%+v err=%v", res, err)
	}

	readOverride := func(subID uuid.UUID) *int {
		var v *int
		if err := conn.Raw(`SELECT throttle_kbps_override FROM subscriptions WHERE id = ?`, subID).Row().Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := readOverride(subRevivable); v == nil || *v != 1 {
		t.Fatalf("subRevivable 断连后应写入 1 kbps，得 %v", v)
	}
	if v := readOverride(subEnded); v == nil || *v != 1 {
		t.Fatalf("subEnded 断连后应写入 1 kbps，得 %v", v)
	}

	// 租约期间：subRevivable 过期（未关续费窗）变为非 active；subEnded 关续费窗进入终态停用
	if err := conn.Exec(`UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '31 days', current_period_end = now() - interval '1 hour' WHERE id = ?`, subRevivable).Error; err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(`UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '32 days', current_period_end = now() - interval '2 hours', renewal_closed_at = now() - interval '1 hour' WHERE id = ?`, subEnded).Error; err != nil {
		t.Fatal(err)
	}

	// SubDeviceLimits 只看 active（此时均跳过），但 SubThrottleStates 不按状态过滤，仍读出两者的 1 kbps
	limits, err := adapter.SubDeviceLimits(ctx, []uuid.UUID{subRevivable, subEnded})
	if err != nil || len(limits) != 0 {
		t.Fatalf("非 active 订阅不应出现在 SubDeviceLimits：len=%d err=%v", len(limits), err)
	}
	states, err := adapter.SubThrottleStates(ctx, []uuid.UUID{subRevivable, subEnded, uuid.New()})
	if err != nil || len(states) != 2 {
		t.Fatalf("SubThrottleStates 应查出 2 条非 active 订阅限速：%+v err=%v", states, err)
	}

	// 推进租约到期后巡检恢复
	wrapped.counts = nil
	if err := conn.Exec(`UPDATE guard_co_use_disconnects SET disconnected_at = disconnected_at - interval '6 minutes', blocked_until = blocked_until - interval '6 minutes' WHERE subscription_id IN (?, ?)`, subRevivable, subEnded).Error; err != nil {
		t.Fatal(err)
	}
	resRestore, err := svc.security.EnforceCoUseDisconnects(adminCtx)
	if err != nil || resRestore.Restored != 2 {
		t.Fatalf("到期巡检应处理 2 条租约恢复：res=%+v err=%v", resRestore, err)
	}

	// subRevivable 即使到期一刻处于 expired（非 active），真实库内也已还原回 80000；之后重新激活为 active 可正常读到 80000
	if err := conn.Exec(`UPDATE subscriptions SET status = 'active', current_period_end = now() + interval '30 days' WHERE id = ?`, subRevivable).Error; err != nil {
		t.Fatal(err)
	}
	gotRevivable, err := svc.sub.Get(ctx, subRevivable, nil)
	if err != nil || gotRevivable.Overrides.Throttle == nil || *gotRevivable.Overrides.Throttle != 80000 {
		t.Fatalf("非 active 到期恢复并重新激活后应还原回 80000 kbps：got=%+v err=%v", gotRevivable.Overrides.Throttle, err)
	}

	// 验证各自租约 restore_reason
	var reasonRevivable, reasonEnded string
	if err := conn.Raw(`SELECT restore_reason FROM guard_co_use_disconnects WHERE subscription_id = ?`, subRevivable).Row().Scan(&reasonRevivable); err != nil {
		t.Fatal(err)
	}
	if err := conn.Raw(`SELECT restore_reason FROM guard_co_use_disconnects WHERE subscription_id = ?`, subEnded).Row().Scan(&reasonEnded); err != nil {
		t.Fatal(err)
	}
	if reasonRevivable != "到期自动恢复" {
		t.Fatalf("subRevivable restore_reason = %q, want 到期自动恢复", reasonRevivable)
	}
	if reasonEnded != "订阅已停用，未还原" {
		t.Fatalf("subEnded restore_reason = %q, want 订阅已停用，未还原", reasonEnded)
	}

	// 4. 巡检读值与写值之间管理员改了限速：下发与还原都只在当前值仍是预期值时才改，不覆盖管理员的新值
	stale := 70000
	if applied, err := adapter.ApplyThrottleKick(ctx, subRevivable, &stale, 1); err != nil || applied {
		t.Fatalf("当前值不是决策时读到的原值时不应下发：applied=%v err=%v", applied, err)
	}
	if v := readOverride(subRevivable); v == nil || *v != 80000 {
		t.Fatalf("未下发时应保留 80000，得 %v", v)
	}
	if restored, err := adapter.RestoreThrottle(ctx, subRevivable, &stale); err != nil || restored {
		t.Fatalf("当前值不是 1 kbps 时不应还原：restored=%v err=%v", restored, err)
	}
	if v := readOverride(subRevivable); v == nil || *v != 80000 {
		t.Fatalf("未还原时应保留管理员的 80000，得 %v", v)
	}
	cur := 80000
	if applied, err := adapter.ApplyThrottleKick(ctx, subRevivable, &cur, 1); err != nil || !applied {
		t.Fatalf("当前值等于原值时应下发：applied=%v err=%v", applied, err)
	}
	if v := readOverride(subRevivable); v == nil || *v != 1 {
		t.Fatalf("下发后应为 1 kbps，得 %v", v)
	}
}
