package service

// 用户端复制订阅链接后的审计（NoteLinkCopied）的 PG 集成测试。

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestNoteLinkCopied(t *testing.T) {
	de, ctx, user, sub := rotateSetup(t)
	token := de.tokenOf(t, ctx, sub.ID)
	hashBefore := activeTokenHash(t, de.env, ctx, sub.ID)
	eventsBefore := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_events WHERE subscription_id = ?`, sub.ID)

	for i := 0; i < 2; i++ {
		if err := de.svc.NoteLinkCopied(userCtx(ctx, user), sub.ID); err != nil {
			t.Fatalf("第 %d 次上报: %v", i+1, err)
		}
	}
	// 每次复制记一条（不去重）；只记审计，不动凭据、不产生订阅事件
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ?`, ActionLinkCopied, sub.ID); n != 2 {
		t.Fatalf("审计 %d 条，想要 2", n)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM audit_events WHERE action = ? AND resource_id = ? AND actor_id = ?`, ActionLinkCopied, sub.ID, user); n != 2 {
		t.Fatalf("操作人是本人的审计 %d 条，想要 2", n)
	}
	if string(activeTokenHash(t, de.env, ctx, sub.ID)) != string(hashBefore) {
		t.Fatal("上报不该换发凭据")
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM subscription_events WHERE subscription_id = ?`, sub.ID); n != eventsBefore {
		t.Fatalf("上报不该产生订阅事件，从 %d 条变成 %d 条", eventsBefore, n)
	}
	var data string
	if err := de.env.row(ctx, `SELECT COALESCE(data::text, '') FROM audit_events WHERE action = ? AND resource_id = ? LIMIT 1`, ActionLinkCopied, sub.ID).Scan(&data); err != nil {
		t.Fatalf("读审计: %v", err)
	}
	if strings.Contains(data, token) || strings.Contains(data, testBaseURL) {
		t.Fatalf("审计里不能出现令牌或链接: %s", data)
	}
}

func TestNoteLinkCopiedNotOwner(t *testing.T) {
	de, ctx, _, sub := rotateSetup(t)
	other := newUser(t, de.env, ctx)
	if err := de.svc.NoteLinkCopied(userCtx(ctx, other), sub.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("别人的订阅: %v", err)
	}
	if n := countRows(t, de.env, ctx, `SELECT count(*) FROM audit_events WHERE action = ?`, ActionLinkCopied); n != 0 {
		t.Fatalf("被拒后不该有审计，有 %d 条", n)
	}
}

func TestNoteLinkCopiedUnknownAndAnonymous(t *testing.T) {
	de, ctx, user, _ := rotateSetup(t)
	if err := de.svc.NoteLinkCopied(userCtx(ctx, user), uuid.New()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在的订阅: %v", err)
	}
	var e *errs.Error
	if err := de.svc.NoteLinkCopied(ctx, uuid.New()); !errors.As(err, &e) || e.Code != errs.Unauthorized {
		t.Fatalf("没登录: %v", err)
	}
}
