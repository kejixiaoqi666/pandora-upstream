package service

import (
	"errors"
	"testing"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 没装配人机验证时拒绝登录（失败关闭），不悄悄跳过。
func TestLoginWithCaptchaNotWiredFailsClosed(t *testing.T) {
	h := newTestService(t)
	h.Users.addUser("nw@example.com", "pass", UserStatusActive)

	_, err := h.S.LoginWithCaptcha(testCtx("203.0.113.7"), authn.AudiencePublic, "nw@example.com", "pass", "tok")
	if !errors.Is(err, errLoginCaptchaNotWired) {
		t.Fatalf("未装配应拒绝: %v", err)
	}
}

// 通过时与 Login 相同；令牌与 action（login）原样交给校验方；门户与后台都走。
func TestLoginWithCaptchaPassesThrough(t *testing.T) {
	h := newTestService(t)
	c := &fakeMailCaptcha{}
	h.S.UseLoginCaptcha(c)
	h.Users.addUser("ok@example.com", "pass", UserStatusActive)
	aid := h.Users.addUser("adm@example.com", "pass", UserStatusActive)
	h.Store.addAdmin(aid)

	tok, err := h.S.LoginWithCaptcha(testCtx("203.0.113.7"), authn.AudiencePublic, "ok@example.com", "pass", "tok-p")
	if err != nil || tok.AccessToken == "" {
		t.Fatalf("门户登录: %v", err)
	}
	tok, err = h.S.LoginWithCaptcha(testCtx("203.0.113.7"), authn.AudienceAdmin, "adm@example.com", "pass", "tok-a")
	if err != nil || tok.AccessToken == "" {
		t.Fatalf("后台登录: %v", err)
	}
	if len(c.tokens) != 2 || c.tokens[0] != "tok-p" || c.tokens[1] != "tok-a" {
		t.Fatalf("tokens %v", c.tokens)
	}
	if identitysvc.CaptchaActionLogin != "login" {
		t.Fatalf("前端 getToken('login') 依赖这个值: %q", identitysvc.CaptchaActionLogin)
	}
	for _, a := range c.actions {
		if a != identitysvc.CaptchaActionLogin {
			t.Fatalf("action %q", a)
		}
	}

	// 口令错仍是口令错，不与验证码混在一起
	if _, err := h.S.LoginWithCaptcha(testCtx("203.0.113.7"), authn.AudiencePublic, "ok@example.com", "bad", "tok"); !errors.Is(err, identitysvc.ErrInvalidCredentials) {
		t.Fatalf("口令错应 invalid creds: %v", err)
	}
}

// 验证码不对：只回 captcha 字段的校验错误（不是口令错），不碰账号、不占失败名额。
// 连续失败远超阈值后，口令正确且验证码通过仍能登录；不存在的账号与存在的账号回的错误完全相同。
func TestLoginWithCaptchaRejectsBeforeCounting(t *testing.T) {
	h := newTestService(t)
	c := &fakeMailCaptcha{err: errs.Invalid(map[string]string{"captcha": "人机验证未通过，请重试"})}
	h.S.UseLoginCaptcha(c)
	h.Users.addUser("victim@example.com", "good", UserStatusActive)
	ctx := testCtx("203.0.113.7")

	for i := 0; i < failureThreshold*3; i++ {
		_, err := h.S.LoginWithCaptcha(ctx, authn.AudiencePublic, "victim@example.com", "good", "bad-token")
		e := errs.As(err)
		if e.Code != errs.ValidationFailed || e.Fields["captcha"] == "" {
			t.Fatalf("第 %d 次应是 captcha 校验错误: %v", i+1, err)
		}
	}
	_, errGhost := h.S.LoginWithCaptcha(ctx, authn.AudienceAdmin, "nobody@example.com", "x", "bad-token")
	if e := errs.As(errGhost); e.Code != errs.ValidationFailed || e.Fields["captcha"] == "" {
		t.Fatalf("不存在的账号也应只是 captcha 错误: %v", errGhost)
	}
	if n := len(h.Audit.events); n != 0 {
		t.Fatalf("验证码不对不应写登录失败审计，写了 %d 条", n)
	}

	c.err = nil
	if _, err := h.S.LoginWithCaptcha(ctx, authn.AudiencePublic, "victim@example.com", "good", "ok"); err != nil {
		t.Fatalf("验证码失败不应占名额，口令对应能登录: %v", err)
	}
}

// 未知的登录域在验证码之前就拒（不白白消耗一次服务商校验）。
func TestLoginWithCaptchaUnknownAudience(t *testing.T) {
	h := newTestService(t)
	c := &fakeMailCaptcha{}
	h.S.UseLoginCaptcha(c)
	_, err := h.S.LoginWithCaptcha(testCtx("203.0.113.7"), "nope", "a@example.com", "p", "t")
	if errs.As(err).Code != errs.BadRequest || len(c.tokens) != 0 {
		t.Fatalf("err %v calls %d", err, len(c.tokens))
	}
}
