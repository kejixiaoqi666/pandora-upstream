package service

import (
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 后台终止订阅：生效中的改 expired、关续费窗口、吊销全部凭据，写两条管理员事件；再终止一次回 409；原因超长 422；账号已注销 409。
func TestPGAdminTerminate(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	admin := newUser(t, e, ctx)
	actx := adminCtx(ctx, admin)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	sub := provision(t, e, ctx, user, planID, versionID, "")

	// 原因选填（11-10 起）：只拦超过 200 字
	if _, err := e.svc.AdminTerminate(actx, sub.ID, strings.Repeat("长", 201)); errs.As(err).Code != errs.ValidationFailed {
		t.Fatalf("原因超长应 422，得到 %v", err)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscriptions WHERE id = ? AND status = 'active'`, sub.ID); n != 1 {
		t.Fatalf("原因被拒后订阅不该动")
	}

	if _, err := e.svc.AdminTerminate(actx, sub.ID, "  用户退出，后台终止  "); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscriptions WHERE id = ? AND status = 'expired' AND renewal_closed_at IS NOT NULL`, sub.ID); n != 1 {
		t.Fatalf("订阅应已 expired 且关窗")
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status <> 'revoked'`, sub.ID); n != 0 {
		t.Fatalf("还有 %d 个有效凭据", n)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND revoked_reason = ?`, sub.ID, RevokedAdminTerminated); n == 0 {
		t.Fatalf("凭据吊销原因应是 %s", RevokedAdminTerminated)
	}
	for _, kind := range []string{EventExpired, EventRenewalClosed} {
		if n := countRows(t, e, ctx, `SELECT count(*) FROM subscription_events
			WHERE subscription_id = ? AND event_type = ? AND actor_kind = 'admin' AND actor_id = ? AND payload->>'reason' = ?`,
			sub.ID, kind, admin, RevokedAdminTerminated); n != 1 {
			t.Fatalf("%s 事件 %d 条", kind, n)
		}
	}

	if _, err := e.svc.AdminTerminate(actx, sub.ID, "重复终止同一份订阅"); err != ErrAlreadyTerminated {
		t.Fatalf("重复终止应 ErrAlreadyTerminated，得到 %v", err)
	}
}

// 属主已注销：终止回 409（账号已注销），订阅不动。
func TestPGAdminTerminateRejectsDeletedOwner(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	admin := newUser(t, e, ctx)
	actx := adminCtx(ctx, admin)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	sub := provision(t, e, ctx, user, planID, versionID, "")
	e.users.markDeleted(user)
	if _, err := e.svc.AdminTerminate(actx, sub.ID, "给已注销账号终止订阅"); errs.As(err).Code != errs.Conflict {
		t.Fatalf("应 409，得到 %v", err)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscription_events WHERE subscription_id = ? AND event_type <> 'activated'`, sub.ID); n != 0 {
		t.Fatalf("不该写事件，得到 %d 条", n)
	}
}

// 永久订阅被终止：期末被截短，permanent 必须同时清掉（否则撞 subscriptions_permanent_horizon 约束或留下矛盾状态）。
func TestPGAdminTerminateClearsPermanent(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	admin := newUser(t, e, ctx)
	actx := adminCtx(ctx, admin)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	sub := provision(t, e, ctx, user, planID, versionID, "")
	e.exec(t, ctx, `UPDATE subscriptions SET current_period_end = current_period_start + interval '100 years', permanent = true WHERE id = ?`, sub.ID)

	if _, err := e.svc.AdminTerminate(actx, sub.ID, "永久订阅终止"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscriptions WHERE id = ? AND status = 'expired' AND permanent = false AND current_period_end < now() + interval '1 day'`, sub.ID); n != 1 {
		t.Fatalf("终止后应 expired、permanent=false 且期末不再是远期哨兵")
	}
}
