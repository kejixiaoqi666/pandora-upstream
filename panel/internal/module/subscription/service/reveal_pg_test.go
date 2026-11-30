package service

// 后台查看订阅地址（AdminReveal）的 PG 集成测试。

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 管理员看到的链接就是用户手里那条：令牌不变、不产生换发事件；过期的订阅也能看；审计只记原因和用户，不记链接。
func TestAdminReveal(t *testing.T) {
	de, ctx, user, sub := rotateSetup(t)
	admin := newUser(t, de.env, ctx)
	lapse(t, de.env, ctx, sub.ID, 1)
	token := de.tokenOf(t, ctx, sub.ID)
	hashBefore := activeTokenHash(t, de.env, ctx, sub.ID)

	res, err := de.svc.AdminReveal(adminCtx(ctx, admin), sub.ID, "  排查用户连不上  ")
	if err != nil {
		t.Fatalf("后台查看链接: %v", err)
	}
	want := testBaseURL + "/" + testPrefix + "/" + token
	if res.URL != want || res.SubscriptionID != sub.ID || res.UserEmail != de.users.emails[user] {
		t.Fatalf("结果 %+v，想要链接 %q", res, want)
	}
	if !bytes.Equal(activeTokenHash(t, de.env, ctx, sub.ID), hashBefore) {
		t.Fatal("查看不该换发凭据")
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_events WHERE subscription_id = ? AND event_type = 'link_rotated'`, sub.ID); n != 0 {
		t.Fatalf("查看不该产生 link_rotated 事件，有 %d 条", n)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM audit_events
		WHERE action = ? AND resource_id = ? AND data->>'reason' = ? AND data->>'user_id' = ?`,
		ActionLinkRevealedByAdmin, sub.ID, "排查用户连不上", user.String()); n != 1 {
		t.Fatalf("审计 %d 条", n)
	}
	var data string
	if err := de.env.row(ctx, `SELECT data::text FROM audit_events WHERE action = ? AND resource_id = ?`,
		ActionLinkRevealedByAdmin, sub.ID).Scan(&data); err != nil {
		t.Fatalf("读审计: %v", err)
	}
	if strings.Contains(data, token) || strings.Contains(data, testBaseURL) {
		t.Fatalf("审计里不能出现令牌或链接: %s", data)
	}
}

func TestAdminRevealValidation(t *testing.T) {
	de, ctx, user, sub := rotateSetup(t)
	admin := newUser(t, de.env, ctx)
	var e *errs.Error
	_, err := de.svc.AdminReveal(adminCtx(ctx, admin), sub.ID, strings.Repeat("长", 201))
	if !errors.As(err, &e) || e.Code != errs.ValidationFailed {
		t.Fatalf("原因超过 200 字: %v", err)
	}
	_, err = de.svc.AdminReveal(userCtx(ctx, user), sub.ID, "排查用户连不上")
	if !errors.As(err, &e) || e.Code != errs.Forbidden {
		t.Fatalf("用户端主体不能看别人的链接: %v", err)
	}
	if _, err := de.svc.AdminReveal(adminCtx(ctx, admin), uuid.New(), "排查用户连不上"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的订阅: %v", err)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM audit_events WHERE action = ?`, ActionLinkRevealedByAdmin); n != 0 {
		t.Fatalf("被拒的请求不该写审计，有 %d 条", n)
	}
}

// 原因可不填：照样写审计，原因记缺省说明。
func TestAdminRevealWithoutReason(t *testing.T) {
	de, ctx, _, sub := rotateSetup(t)
	admin := newUser(t, de.env, ctx)
	if _, err := de.svc.AdminReveal(adminCtx(ctx, admin), sub.ID, "  "); err != nil {
		t.Fatalf("不填原因: %v", err)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ? AND data->>'reason' = ?`,
		ActionLinkRevealedByAdmin, sub.ID, "后台复制订阅链接"); n != 1 {
		t.Fatalf("审计 %d 条", n)
	}
}

// 没有有效凭据（已吊销）时回 404，也不写审计。
func TestAdminRevealRevoked(t *testing.T) {
	de, ctx, _, sub := rotateSetup(t)
	admin := newUser(t, de.env, ctx)
	de.exec(t, ctx, `UPDATE subscription_credentials SET status = 'revoked', revoked_reason = 'test', revoked_at = now() WHERE subscription_id = ?`, sub.ID)
	if _, err := de.svc.AdminReveal(adminCtx(ctx, admin), sub.ID, "排查用户连不上"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("已吊销: %v", err)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM audit_events WHERE action = ?`, ActionLinkRevealedByAdmin); n != 0 {
		t.Fatalf("没有链接可看时不该写审计，有 %d 条", n)
	}
}

// 没装配分发（没有链接前缀与密钥）时回 ErrDeliveryUnavailable，不泄露任何东西。
func TestAdminRevealNeedsDelivery(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	admin := newUser(t, e, ctx)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	sub := provision(t, e, ctx, user, planID, versionID, "")
	if _, err := e.svc.AdminReveal(adminCtx(ctx, admin), sub.ID, "排查用户连不上"); !errors.Is(err, ErrDeliveryUnavailable) {
		t.Fatalf("没装配分发: %v", err)
	}
}

// 后台取订阅地址只有「复制订阅地址」一个入口（待拍板清单第 69 项）：每复制一次写一条审计，
// 换发之后再复制拿到的是新地址（同样写审计），换发本身不回地址。
func TestAdminRevealAuditsEveryCopyAndFollowsRotation(t *testing.T) {
	de, ctx, _, sub := rotateSetup(t)
	admin := newUser(t, de.env, ctx)
	actx := adminCtx(ctx, admin)
	first, err := de.svc.AdminReveal(actx, sub.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := de.svc.AdminReveal(actx, sub.ID, ""); err != nil {
		t.Fatal(err)
	}
	countReveals := func() int {
		return countRows(t, de.env, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?`, ActionLinkRevealedByAdmin, sub.ID)
	}
	if n := countReveals(); n != 2 {
		t.Fatalf("复制两次应写两条审计，有 %d 条", n)
	}
	rot, err := de.svc.AdminRotate(actx, sub.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if rot.SubscriptionID != sub.ID || rot.UserEmail == "" {
		t.Fatalf("换发结果 %+v", rot)
	}
	after, err := de.svc.AdminReveal(actx, sub.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if after.URL == first.URL || !strings.HasSuffix(after.URL, "/"+de.tokenOf(t, ctx, sub.ID)) {
		t.Fatalf("换发后复制应拿到新地址：前 %q 后 %q", first.URL, after.URL)
	}
	if n := countReveals(); n != 3 {
		t.Fatalf("换发后复制也要写审计，有 %d 条", n)
	}
}
