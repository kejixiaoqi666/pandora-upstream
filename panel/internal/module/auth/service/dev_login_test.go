//go:build dev

package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 一键登录与口令登录同口径分端：后台只给管理员、用户端不给管理员、停用账号谁都不给；
// 成功时建的是真会话：refresh 能照常轮换，审计记 auth.dev_login。
func TestDevLoginAudienceRulesAndRealSession(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.40")
	h.Users.addUser("user@example.test", "pass", UserStatusActive)
	h.Users.addUser("off@example.test", "pass", "disabled")
	staff := h.Users.addUser("admin@example.test", "pass", UserStatusActive)
	h.Store.addAdmin(staff)

	for _, c := range []struct{ aud, email string }{
		{authn.AudienceAdmin, "user@example.test"},
		{authn.AudiencePublic, "admin@example.test"},
		{authn.AudiencePublic, "off@example.test"},
	} {
		if _, err := h.S.DevLogin(ctx, c.aud, c.email); errs.As(err).Code != errs.Conflict {
			t.Errorf("%s %s：应回 409，得到 %v", c.aud, c.email, err)
		}
	}

	for _, c := range []struct{ aud, email string }{
		{authn.AudiencePublic, "USER@example.test"}, // 邮箱按登录同口径归一
		{authn.AudienceAdmin, "admin@example.test"},
	} {
		tok, err := h.S.DevLogin(ctx, c.aud, c.email)
		if err != nil || tok.AccessToken == "" || tok.Refresh == "" {
			t.Fatalf("%s %s：%+v %v", c.aud, c.email, tok, err)
		}
		if _, err := h.S.Refresh(ctx, c.aud, tok.Refresh); err != nil {
			t.Fatalf("%s：一键登录的 refresh 换不了令牌：%v", c.aud, err)
		}
	}
	n := 0
	for _, r := range h.Audit.events {
		if r.ev.Action == "auth.dev_login" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("auth.dev_login 审计 %d 条，应为 2", n)
	}
}
