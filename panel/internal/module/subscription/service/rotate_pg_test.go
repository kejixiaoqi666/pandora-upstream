package service

// 换链接（用户端、后台）的 PG 集成测试。

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// spyLinkNotifier 记录 LinkRotatedByAdmin 调用，供换链接通知测试用。
type spyLinkNotifier struct {
	calls []LinkRotatedNotice
	err   error
}

func (s *spyLinkNotifier) LinkRotatedByAdmin(_ context.Context, n LinkRotatedNotice) error {
	s.calls = append(s.calls, n)
	return s.err
}

// rotateSetup 开一份生效中的订阅（装配分发与线路来源）。
func rotateSetup(t *testing.T) (*deliveryEnv, context.Context, uuid.UUID, Subscription) {
	t.Helper()
	de := newDeliveryEnv(t, true)
	ctx := de.txCtx()
	user := newUser(t, de.env, ctx)
	planID, versionID := newPlan(t, de.env, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	return de, ctx, user, provision(t, de.env, ctx, user, planID, versionID, "")
}

// activeTokenHash 取一份订阅当前有效凭据的令牌哈希。
func activeTokenHash(t *testing.T, e *env, ctx context.Context, subID uuid.UUID) []byte {
	t.Helper()
	var h []byte
	if err := e.row(ctx, `SELECT token_hash FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, subID).Scan(&h); err != nil {
		t.Fatalf("读有效凭据: %v", err)
	}
	return h
}

// proxyUUIDOf 取订阅的节点身份。
func proxyUUIDOf(t *testing.T, e *env, ctx context.Context, subID uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := e.row(ctx, `SELECT proxy_uuid FROM subscriptions WHERE id = ?`, subID).Scan(&id); err != nil {
		t.Fatalf("读 proxy_uuid: %v", err)
	}
	return id
}

// assertRotated 核对一次换链接后的凭据形状：旧的吊销（rotated、无宽限、rotated_count=1），有效的恰好一条且不是旧的。
func assertRotated(t *testing.T, e *env, ctx context.Context, subID uuid.UUID, oldHash []byte) {
	t.Helper()
	var status, reason string
	var graceNull bool
	var rotated int
	if err := e.row(ctx, `SELECT status, revoked_reason, grace_until IS NULL, rotated_count
		FROM subscription_credentials WHERE token_hash = ?`, oldHash).Scan(&status, &reason, &graceNull, &rotated); err != nil {
		t.Fatalf("读旧凭据: %v", err)
	}
	if status != "revoked" || reason != rotateReason || !graceNull || rotated != 1 {
		t.Fatalf("旧凭据 status=%s reason=%s grace_null=%v rotated_count=%d", status, reason, graceNull, rotated)
	}
	if n := countRows(t, e, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, subID); n != 1 {
		t.Fatalf("有效凭据 %d 条", n)
	}
	if bytes.Equal(activeTokenHash(t, e, ctx, subID), oldHash) {
		t.Fatal("有效凭据还是旧的")
	}
}

func TestMyRotate(t *testing.T) {
	de, ctx, user, sub := rotateSetup(t)
	old := de.tokenOf(t, ctx, sub.ID)
	oldHash := activeTokenHash(t, de.env, ctx, sub.ID)
	oldProxy := proxyUUIDOf(t, de.env, ctx, sub.ID)

	url, err := de.svc.MyRotate(userCtx(ctx, user), sub.ID)
	if err != nil {
		t.Fatalf("换链接: %v", err)
	}
	fresh := de.tokenOf(t, ctx, sub.ID)
	base := testBaseURL + "/" + testPrefix + "/"
	if !strings.HasPrefix(url, base) || strings.TrimPrefix(url, base) != fresh || fresh == old {
		t.Fatalf("新链接 %q，新令牌 %q，旧令牌 %q", url, fresh, old)
	}
	assertRotated(t, de.env, ctx, sub.ID, oldHash)
	if proxyUUIDOf(t, de.env, ctx, sub.ID) == oldProxy {
		t.Fatal("proxy_uuid 没换")
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_events
		WHERE subscription_id = ? AND event_type = 'link_rotated' AND actor_kind = 'user' AND actor_id = ?`, sub.ID, user); n != 1 {
		t.Fatalf("link_rotated 事件 %d 条", n)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?`,
		ActionLinkRotated, sub.ID); n != 1 {
		t.Fatalf("审计 %d 条", n)
	}

	pctx := pullCtx(ctx, "198.51.100.7", "clash")
	if _, err := de.svc.Pull(pctx, PullRequest{Prefix: testPrefix, Token: old}); !errors.Is(err, ErrPullDenied) {
		t.Fatalf("旧令牌应立即失效: %v", err)
	}
	if _, err := de.svc.Pull(pctx, PullRequest{Prefix: testPrefix, Token: fresh}); err != nil {
		t.Fatalf("新令牌拉取: %v", err)
	}
}

func TestMyRotateExpired(t *testing.T) {
	de, ctx, user, sub := rotateSetup(t)
	before := activeTokenHash(t, de.env, ctx, sub.ID)
	lapse(t, de.env, ctx, sub.ID, 1)
	if _, err := de.svc.MyRotate(userCtx(ctx, user), sub.ID); !errors.Is(err, ErrRotateWhileExpired) {
		t.Fatalf("过期换链接: %v", err)
	}
	if !bytes.Equal(activeTokenHash(t, de.env, ctx, sub.ID), before) {
		t.Fatal("被拒后凭据不该变")
	}
}

func TestMyRotateNotOwner(t *testing.T) {
	de, ctx, _, sub := rotateSetup(t)
	other := newUser(t, de.env, ctx)
	if _, err := de.svc.MyRotate(userCtx(ctx, other), sub.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人的订阅: %v", err)
	}
}

func TestMyRotateNeedsDelivery(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	sub := provision(t, e, ctx, user, planID, versionID, "")
	before := activeTokenHash(t, e, ctx, sub.ID)
	if _, err := e.svc.MyRotate(userCtx(ctx, user), sub.ID); !errors.Is(err, ErrDeliveryUnavailable) {
		t.Fatalf("没装配分发: %v", err)
	}
	if !bytes.Equal(activeTokenHash(t, e, ctx, sub.ID), before) {
		t.Fatal("没装配分发时凭据不该变")
	}
}

func TestAdminRotate(t *testing.T) {
	de, ctx, user, sub := rotateSetup(t)
	admin := newUser(t, de.env, ctx)
	// 后台不看状态：过期的也能换
	lapse(t, de.env, ctx, sub.ID, 1)
	oldHash := activeTokenHash(t, de.env, ctx, sub.ID)
	res, err := de.svc.AdminRotate(adminCtx(ctx, admin), sub.ID, "  用户说链接泄露了  ")
	if err != nil {
		t.Fatalf("后台换链接: %v", err)
	}
	if res.SubscriptionID != sub.ID || res.UserEmail != de.users.emails[user] {
		t.Fatalf("结果 %+v", res)
	}
	assertRotated(t, de.env, ctx, sub.ID, oldHash)
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_events
		WHERE subscription_id = ? AND event_type = 'link_rotated' AND actor_kind = 'admin' AND actor_id = ?`, sub.ID, admin); n != 1 {
		t.Fatalf("后台 link_rotated 事件 %d 条", n)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM audit_events
		WHERE action = ? AND resource_id = ? AND data->>'reason' = ? AND data->>'user_id' = ?`,
		ActionLinkRotatedByAdmin, sub.ID, "用户说链接泄露了", user.String()); n != 1 {
		t.Fatalf("后台审计 %d 条", n)
	}
}

func TestAdminRotateValidation(t *testing.T) {
	de, ctx, user, sub := rotateSetup(t)
	admin := newUser(t, de.env, ctx)
	// 原因选填（11-10 起）：只拦超过 200 字
	_, err := de.svc.AdminRotate(adminCtx(ctx, admin), sub.ID, strings.Repeat("长", 201))
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.ValidationFailed {
		t.Fatalf("原因超长: %v", err)
	}
	_, err = de.svc.AdminRotate(userCtx(ctx, user), sub.ID, "用户说链接泄露了")
	if !errors.As(err, &e) || e.Code != errs.Forbidden {
		t.Fatalf("用户端主体: %v", err)
	}
	if _, err := de.svc.AdminRotate(adminCtx(ctx, admin), uuid.New(), "用户说链接泄露了"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的订阅: %v", err)
	}
}

func TestAdminRotateNotifiesOwner(t *testing.T) {
	de, ctx, user, sub := rotateSetup(t)
	spy := &spyLinkNotifier{}
	de.svc.UseLinkNotifier(spy)
	admin := newUser(t, de.env, ctx)
	if _, err := de.svc.AdminRotate(adminCtx(ctx, admin), sub.ID, "用户说链接泄露了"); err != nil {
		t.Fatalf("后台换链接: %v", err)
	}
	if len(spy.calls) != 1 {
		t.Fatalf("通知 %d 次", len(spy.calls))
	}
	c := spy.calls[0]
	if c.UserID != user || c.SubscriptionID != sub.ID || c.PlanID != sub.PlanID || c.RotatedAt.IsZero() {
		t.Fatalf("通知 %+v", c)
	}
}

func TestMyRotateDoesNotNotify(t *testing.T) {
	de, ctx, user, sub := rotateSetup(t)
	spy := &spyLinkNotifier{}
	de.svc.UseLinkNotifier(spy)
	if _, err := de.svc.MyRotate(userCtx(ctx, user), sub.ID); err != nil {
		t.Fatalf("用户端换链接: %v", err)
	}
	if len(spy.calls) != 0 {
		t.Fatalf("用户端换链接不该通知，有 %d 次", len(spy.calls))
	}
}

func TestAdminRotateNotifierError(t *testing.T) {
	de, ctx, _, sub := rotateSetup(t)
	boom := errors.New("boom")
	spy := &spyLinkNotifier{err: boom}
	de.svc.UseLinkNotifier(spy)
	admin := newUser(t, de.env, ctx)
	_, err := de.svc.AdminRotate(adminCtx(ctx, admin), sub.ID, "用户说链接泄露了")
	if !errors.Is(err, boom) {
		t.Fatalf("通知失败应回滚: %v", err)
	}
}

// TestUserIDBySubTokenPG：后台用户搜索按订阅令牌找主人，只认完整令牌（裸令牌、整条链接都行），
// 前缀、只差一位都找不到；换掉的旧链接仍认得出是谁的。
func TestUserIDBySubTokenPG(t *testing.T) {
	de, ctx, user, sub := rotateSetup(t)
	other := newUser(t, de.env, ctx)
	planID, versionID := newPlan(t, de.env, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(10 * gib)})
	otherSub := provision(t, de.env, ctx, other, planID, versionID, "")

	token := de.tokenOf(t, ctx, sub.ID)
	link := testBaseURL + "/" + testPrefix + "/" + token
	last := "A"
	if strings.HasSuffix(token, "A") {
		last = "B"
	}
	for _, c := range []struct {
		name, q string
		want    uuid.UUID
	}{
		{"裸令牌", token, user},
		{"整条链接", link, user},
		{"链接带扩展名与查询串", link + ".yaml?flag=clash", user},
		{"前后空白", "  " + link + "\n", user},
		{"不带协议头、带查询串", "sub.example.test/" + testPrefix + "/" + token + ".yaml?flag=clash#x", user},
		{"别人的令牌", de.tokenOf(t, ctx, otherSub.ID), other},
		{"前 16 位", token[:16], uuid.Nil},
		{"只差最后一位的前缀", token[:len(token)-1], uuid.Nil},
		{"改了最后一位", token[:len(token)-1] + last, uuid.Nil},
		{"多一位", token + "x", uuid.Nil},
		{"太短", token[:15], uuid.Nil},
	} {
		got, ok, err := de.svc.UserIDBySubToken(ctx, c.q)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if ok != (c.want != uuid.Nil) || got != c.want {
			t.Errorf("%s: 得到 %v %v，要 %v", c.name, got, ok, c.want)
		}
	}

	// 换链接之后：旧令牌照样认得出主人（用户拿旧链接来问），新令牌也是
	operator := newUser(t, de.env, ctx)
	if _, err := de.svc.AdminRotate(adminCtx(ctx, operator), sub.ID, ""); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{token, de.tokenOf(t, ctx, sub.ID)} {
		if got, ok, err := de.svc.UserIDBySubToken(ctx, q); err != nil || !ok || got != user {
			t.Fatalf("换链接后: %v %v %v", got, ok, err)
		}
	}
}
