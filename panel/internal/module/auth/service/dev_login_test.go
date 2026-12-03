//go:build dev

package service

import (
	"context"
	"slices"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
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

// 停用加吊销插在「查到账号」与「建会话」之间：纪元要在看状态之前读，这一次一键登录必须失败、不留会话
// （审查 O1 第 3 条：先看状态后读纪元时，会拿着吊销后的新纪元给已停用的账号签出有效会话）。
// 两个窗口都测：查到账号之后（onFind），和重读状态之后（onGet，第二轮审查：只测前一个时把读纪元挪到重读之后照样全绿）。
func TestDevLoginEpochRace(t *testing.T) {
	for _, window := range []string{"onFind", "onGet"} {
		t.Run(window, func(t *testing.T) {
			h := newTestService(t)
			ctx := testCtx("203.0.113.41")
			uid := h.Users.addUser("race@example.test", "pass", UserStatusActive)
			fired := false
			hook := func() {
				if fired {
					return
				}
				fired = true
				h.Users.mu.Lock()
				u := h.Users.users[uid]
				u.Status = "disabled"
				h.Users.users[uid] = u
				h.Users.mu.Unlock()
				if err := h.S.RevokeUser(ctx, uid, ""); err != nil {
					t.Errorf("RevokeUser: %v", err)
				}
			}
			if window == "onFind" {
				h.Users.onFind = hook
			} else {
				h.Users.onGet = hook
			}
			tok, err := h.S.DevLogin(ctx, authn.AudiencePublic, "race@example.test")
			if !fired {
				t.Fatalf("%s 钩子没被调用，测不到这个窗口", window)
			}
			if err == nil {
				t.Fatalf("停用并吊销后仍签出了会话：%+v", tok)
			}
			if n := userSessCount(ctx, h, uid); n != 0 {
				t.Fatalf("不该留下会话，得 %d", n)
			}
		})
	}
}

type noteRecorder struct{ ids []uuid.UUID }

func (r *noteRecorder) NoteLogin(_ context.Context, id uuid.UUID) { r.ids = append(r.ids, id) }

// 与口令登录一致：成功后记最后登录时间；用户端登录还通知防御中心记来源，后台不通知。
func TestDevLoginTouchesLastLoginAndNotes(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.42")
	obs := &noteRecorder{}
	h.S.UseLoginObserver(obs)
	user := h.Users.addUser("user@example.test", "pass", UserStatusActive)
	staff := h.Users.addUser("admin@example.test", "pass", UserStatusActive)
	h.Store.addAdmin(staff)
	if _, err := h.S.DevLogin(ctx, authn.AudiencePublic, "user@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.S.DevLogin(ctx, authn.AudienceAdmin, "admin@example.test"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(h.Users.touched, []uuid.UUID{user, staff}) {
		t.Fatalf("TouchLastLogin = %v，应为用户端、后台各一次", h.Users.touched)
	}
	if !slices.Equal(obs.ids, []uuid.UUID{user}) {
		t.Fatalf("NoteLogin = %v，应只有用户端那次", obs.ids)
	}
}
