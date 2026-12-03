package service

import (
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 开了两步验证的账号：口令对了只给凭证、不建会话；码对了才建会话，amr 记口令加动态码；凭证只能用一次。
func TestLoginTwoFactorChallenge(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	uid := h.Users.addUser("tf@example.com", "secret-pass", UserStatusActive)
	h.Users.twoFactor = map[uuid.UUID]string{}
	h.Users.twoFactor[uid] = "246810"

	tok, err := h.S.Login(ctx, authn.AudiencePublic, "tf@example.com", "secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "" || tok.Refresh != "" || tok.SecondFactor == "" || tok.SecondFactorExpiresIn != 300 {
		t.Fatalf("第一步不该发令牌：%+v", tok)
	}
	if n := userSessCount(ctx, h, uid); n != 0 {
		t.Fatalf("第一步不该建会话：%d", n)
	}
	if n := len(loginSuccessEvents(h.Audit)); n != 0 {
		t.Fatalf("第一步不该写登录成功审计：%d", n)
	}

	if _, err := h.S.CompleteSecondFactor(ctx, authn.AudiencePublic, tok.SecondFactor, "111111"); !errors.Is(err, identitysvc.ErrSecondFactorInvalid) {
		t.Fatalf("错码应拒：%v", err)
	}
	if _, err := h.S.CompleteSecondFactor(ctx, authn.AudienceAdmin, tok.SecondFactor, "246810"); !errors.Is(err, errSecondFactorExpired) {
		t.Fatalf("用户端的凭证拿到后台用应拒：%v", err)
	}
	done, err := h.S.CompleteSecondFactor(ctx, authn.AudiencePublic, tok.SecondFactor, "246810")
	if err != nil {
		t.Fatal(err)
	}
	p, err := h.S.Authenticate(ctx, authn.AudiencePublic, done.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	if p.UserID != uid || !hasAMR(p.AMR, amrPassword) || !hasAMR(p.AMR, identitysvc.SecondFactorOTP) {
		t.Fatalf("主体 %+v", p)
	}
	ev := loginSuccessEvents(h.Audit)
	if len(ev) != 1 || ev[0].ev.Data["second_factor"] != identitysvc.SecondFactorOTP {
		t.Fatalf("登录审计 %+v", ev)
	}
	if _, err := h.S.CompleteSecondFactor(ctx, authn.AudiencePublic, tok.SecondFactor, "246810"); !errors.Is(err, errSecondFactorExpired) {
		t.Fatalf("凭证只能用一次：%v", err)
	}
}

// 没开两步验证的账号照旧一步登录（用户定「2FA 和正常登录都支持」）。
func TestLoginWithoutTwoFactorUnchanged(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	h.Users.addUser("plain@example.com", "secret-pass", UserStatusActive)
	tok, err := h.S.Login(ctx, authn.AudiencePublic, "plain@example.com", "secret-pass")
	if err != nil || tok.AccessToken == "" || tok.SecondFactor != "" {
		t.Fatalf("应一步登录：%+v %v", tok, err)
	}
}

// 口令与动态码共用账号的失败计数：重新输对口令不清零，每张凭证另限 5 次。
func TestSecondFactorSharesFailureCounter(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	uid := h.Users.addUser("tf-lock@example.com", "secret-pass", UserStatusActive)
	h.Users.twoFactor = map[uuid.UUID]string{uid: "246810"}

	first, err := h.S.Login(ctx, authn.AudiencePublic, "tf-lock@example.com", "secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < secondFactorAttempts; i++ {
		if _, err := h.S.CompleteSecondFactor(ctx, authn.AudiencePublic, first.SecondFactor, "000000"); !errors.Is(err, identitysvc.ErrSecondFactorInvalid) {
			t.Fatalf("第 %d 次错码：%v", i+1, err)
		}
	}
	if _, err := h.S.CompleteSecondFactor(ctx, authn.AudiencePublic, first.SecondFactor, "246810"); !errors.Is(err, errSecondFactorExpired) {
		t.Fatalf("一张凭证试满 5 次后应作废，码对也不行：%v", err)
	}

	second, err := h.S.Login(ctx, authn.AudiencePublic, "tf-lock@example.com", "secret-pass")
	if err != nil {
		t.Fatalf("口令对应还能拿新凭证：%v", err)
	}
	for i := 0; i < failureThreshold-secondFactorAttempts; i++ {
		_, _ = h.S.CompleteSecondFactor(ctx, authn.AudiencePublic, second.SecondFactor, "000000")
	}
	// 错满 10 次：口令对也 429，说明第一步没有把计数清零
	if _, err := h.S.Login(ctx, authn.AudiencePublic, "tf-lock@example.com", "secret-pass"); errs.As(err).Code != errs.RateLimited {
		t.Fatalf("错码满 10 次后应暂停：%v", err)
	}
}

// 一张凭证并发试错码：走到校验的恰好是 5 次。作废凭证时若连次数键一起删，已读过凭证的请求会在新键上从 1 重数、
// 越过上限（审查跑出过每轮 5 到 10 次），所以多跑几轮，每轮都要恰好 5。
func TestSecondFactorAttemptsHoldUnderConcurrency(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	uid := h.Users.addUser("tf-race@example.com", "secret-pass", UserStatusActive)
	h.Users.twoFactor = map[uuid.UUID]string{uid: "246810"}
	for round := 0; round < 5; round++ {
		// 账号级 10 次上限会先把多出来的挡住，每轮清零才看得出单凭证的上限
		if err := h.S.ClearLoginFailures(ctx, uid); err != nil {
			t.Fatal(err)
		}
		tok, err := h.S.Login(ctx, authn.AudiencePublic, "tf-race@example.com", "secret-pass")
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var wg sync.WaitGroup
		reached := 0
		for i := 0; i < 30; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := h.S.CompleteSecondFactor(ctx, authn.AudiencePublic, tok.SecondFactor, "000000")
				if errors.Is(err, identitysvc.ErrSecondFactorInvalid) {
					mu.Lock()
					reached++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if reached != secondFactorAttempts {
			t.Fatalf("第 %d 轮：走到校验 %d 次，应恰好 %d 次", round+1, reached, secondFactorAttempts)
		}
		if _, err := h.S.CompleteSecondFactor(ctx, authn.AudiencePublic, tok.SecondFactor, "246810"); !errors.Is(err, errSecondFactorExpired) {
			t.Fatalf("第 %d 轮：试满后码对也应作废：%v", round+1, err)
		}
	}
}

// 两步之间改了密（纪元变了）：码对也不建会话。
func TestSecondFactorEpochChanged(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.7")
	uid := h.Users.addUser("tf-epoch@example.com", "secret-pass", UserStatusActive)
	h.Users.twoFactor = map[uuid.UUID]string{uid: "246810"}
	tok, err := h.S.Login(ctx, authn.AudiencePublic, "tf-epoch@example.com", "secret-pass")
	if err != nil {
		t.Fatal(err)
	}
	_ = h.RDB.Incr(ctx, epochKey(uid)).Err()
	if _, err := h.S.CompleteSecondFactor(ctx, authn.AudiencePublic, tok.SecondFactor, "246810"); !errors.Is(err, errSecondFactorExpired) {
		t.Fatalf("纪元变了应拒：%v", err)
	}
	if n := userSessCount(ctx, h, uid); n != 0 {
		t.Fatalf("不该建会话：%d", n)
	}
}

// 邮件链接登录对开了两步验证的账号也要动态码（用户 11-13 定），amr 记邮件链接加动态码。
func TestMailLinkLoginRequiresSecondFactor(t *testing.T) {
	h := newTestService(t)
	ctx := testCtx("203.0.113.9")
	uid := h.Users.addUser("tf-mail@example.com", "pass", UserStatusActive)
	h.Users.twoFactor = map[uuid.UUID]string{uid: "135790"}
	epoch, err := h.S.sessions.epoch(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	token := "mail-two-factor"
	if err := h.S.sessions.issueMailLink(ctx, uid, hashSecret(token), epoch, mailLinkTTL); err != nil {
		t.Fatal(err)
	}
	tok, err := h.S.ConsumeMailLogin(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if tok.AccessToken != "" || tok.SecondFactor == "" {
		t.Fatalf("邮件链接第一步不该发令牌：%+v", tok)
	}
	done, err := h.S.CompleteSecondFactor(ctx, authn.AudiencePublic, tok.SecondFactor, "135790")
	if err != nil {
		t.Fatal(err)
	}
	p, err := h.S.Authenticate(ctx, authn.AudiencePublic, done.AccessToken)
	if err != nil || !hasAMR(p.AMR, amrMailLink) || !hasAMR(p.AMR, identitysvc.SecondFactorOTP) {
		t.Fatalf("主体 %+v %v", p, err)
	}
}
