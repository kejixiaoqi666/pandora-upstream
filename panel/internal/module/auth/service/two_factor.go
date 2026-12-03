package service

// 两步验证登录（批 7，用户 11-13 定）：开了 2FA 的账号，口令登录（用户端与后台）与邮件链接登录在第一步通过后不建会话，
// 只给一张 5 分钟的「待验证」凭证；再交动态码或恢复码（CompleteSecondFactor）才建会话、发令牌。
// 快捷登录链接由已登录（已过两步）的会话签发，不再要第二步。
//
// 失败计数：第二步的错码计进同一个账号登录失败计数（lf:），第一步口令对时只退回名额、不清零，
// 所以口令与动态码合起来 15 分钟最多错 10 次，重新输口令换不来新的额度；每张凭证另外最多试 5 次。

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

const (
	secondFactorTTL      = 5 * time.Minute
	secondFactorAttempts = 5 // 每张凭证最多试几次
	reasonSecondFactor   = "invalid_second_factor"
)

var errSecondFactorExpired = errs.Newf(errs.Unauthorized, "验证已超时，请重新登录")

// secondFactorChallenge 是 Redis 里一张待验证凭证记下的东西。
type secondFactorChallenge struct {
	UserID   uuid.UUID
	Audience string
	Epoch    string // 第一步验口令之前读到的凭据纪元：之间改了密、被停用就不建会话
	AMR      string // 第一步的方式（password / mail_link）
}

// challengeSecondFactor 登记一张待验证凭证，返回只含凭证的 Tokens（不建会话、不发令牌）。
func (s *Service) challengeSecondFactor(ctx context.Context, c secondFactorChallenge) (Tokens, error) {
	token, err := newSecret()
	if err != nil {
		return Tokens{}, errs.Wrap(errs.Internal, err)
	}
	if err := s.sessions.putSecondFactor(ctx, hashSecret(token), c, secondFactorTTL); err != nil {
		return Tokens{}, errs.Wrap(errs.Unavailable, err)
	}
	return Tokens{UserID: c.UserID, SecondFactor: token, SecondFactorExpiresIn: int(secondFactorTTL / time.Second)}, nil
}

// CompleteSecondFactor 用待验证凭证加动态码（或恢复码）完成登录。audience 是这次请求所在的域，必须与第一步一致。
func (s *Service) CompleteSecondFactor(ctx context.Context, audience, token, code string) (Tokens, error) {
	if s.issuer(audience) == nil {
		return Tokens{}, errs.Newf(errs.BadRequest, "未知的登录域")
	}
	if token == "" || len(token) > 128 {
		return Tokens{}, errSecondFactorExpired
	}
	if strings.TrimSpace(code) == "" {
		return Tokens{}, errs.Invalid(map[string]string{"code": "请输入动态码"})
	}
	hash := hashSecret(token)
	c, tries, ok, err := s.sessions.trySecondFactor(ctx, hash, secondFactorTTL)
	if err != nil {
		return Tokens{}, errs.Wrap(errs.Unavailable, err)
	}
	if !ok || c.Audience != audience {
		return Tokens{}, errSecondFactorExpired
	}
	if tries > secondFactorAttempts {
		s.dropSecondFactor(ctx, hash)
		return Tokens{}, errSecondFactorExpired
	}

	key := failureKey(c.UserID, "")
	n, ttl, err := s.sessions.attempts.Incr(ctx, key, failureWindow, failureThreshold, failurePause)
	if err != nil {
		return Tokens{}, errs.Wrap(errs.Unavailable, err)
	}
	if n > failureThreshold {
		retry := int(math.Ceil(ttl.Seconds()))
		if retry < 1 {
			retry = int(failurePause / time.Second)
		}
		e := errs.Newf(errs.RateLimited, "登录失败次数过多，请稍后再试")
		e.RetryAfterSeconds = retry
		return Tokens{}, e
	}

	method, err := s.users.VerifySecondFactor(ctx, c.UserID, code)
	if err != nil {
		if errors.Is(err, identitysvc.ErrSecondFactorInvalid) {
			uid := c.UserID
			eh := ""
			if u, gerr := s.users.Get(ctx, uid); gerr == nil {
				eh = s.emailHash(u.Email)
			}
			s.loginFailed(ctx, audience, eh, &uid, reasonSecondFactor)
			return Tokens{}, err
		}
		if rerr := s.sessions.attempts.Release(ctx, key); rerr != nil {
			plog.From(ctx).Warn("退回登录失败名额失败", zap.Error(rerr))
		}
		if errors.Is(err, identitysvc.ErrTwoFactorNotEnabled) {
			// 两步之间被后台关掉了：凭证作废，让他重新登录（那时就不用第二步了）
			s.dropSecondFactor(ctx, hash)
			return Tokens{}, errSecondFactorExpired
		}
		return Tokens{}, err
	}

	// 码对了才把凭证用掉；两个请求同时带对的码时只有一个拿得到（动态码同一时间片也只认一次）
	if used, err := s.sessions.consumeSecondFactor(ctx, hash); err != nil {
		return Tokens{}, errs.Wrap(errs.Unavailable, err)
	} else if !used {
		return Tokens{}, errSecondFactorExpired
	}
	if err := s.sessions.attempts.Reset(ctx, key); err != nil {
		plog.From(ctx).Warn("清除登录失败计数失败", zap.Error(err))
	}
	return s.finishSecondFactor(ctx, c, method)
}

// finishSecondFactor 复核账号（状态、纪元、域与管理员身份）后建会话、写登录审计。
func (s *Service) finishSecondFactor(ctx context.Context, c secondFactorChallenge, method string) (Tokens, error) {
	now := s.now()
	cur, err := s.sessions.epoch(ctx, c.UserID)
	if err != nil {
		return Tokens{}, errs.Wrap(errs.Unavailable, err)
	}
	if cur != c.Epoch {
		return Tokens{}, errSecondFactorExpired
	}
	u, err := s.users.Get(ctx, c.UserID)
	if err != nil {
		if errs.As(err).Code == errs.NotFound {
			return Tokens{}, errSecondFactorExpired
		}
		return Tokens{}, err
	}
	if u.Status != UserStatusActive {
		return Tokens{}, errAccountDisabled
	}
	admin, err := s.store.IsAdmin(ctx, c.UserID)
	if err != nil {
		return Tokens{}, errs.Wrap(errs.Internal, err)
	}
	if admin != (c.Audience == authn.AudienceAdmin) {
		return Tokens{}, errSecondFactorExpired
	}

	amr := []string{c.AMR, method}
	rec, refresh, err := s.newSession(ctx, c.UserID, c.Audience, amr, c.Epoch, now)
	if err != nil {
		return Tokens{}, err
	}
	access, expiresIn, err := s.issueAccess(c.Audience, c.UserID, rec.ID, rec.AMR, now)
	if err != nil {
		return Tokens{}, err
	}
	action := "user.login"
	if c.AMR == amrMailLink {
		action = "auth.mail_link_login"
	}
	actx := authn.With(ctx, authn.Principal{UserID: c.UserID, SessionID: rec.ID, Audience: c.Audience, AMR: rec.AMR})
	if err := s.tx.Do(actx, func(ctx context.Context) error {
		sid := uuid.MustParse(rec.ID)
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action:       action,
			ResourceType: "session",
			ResourceID:   &sid,
			Data:         map[string]any{"auth_method": c.AMR, "second_factor": method},
		}); err != nil {
			return err
		}
		ok, err := s.sessions.create(ctx, rec, now)
		if err != nil {
			return errs.Wrap(errs.Unavailable, err)
		}
		if !ok {
			return errSecondFactorExpired
		}
		return nil
	}); err != nil {
		return Tokens{}, err
	}

	if err := s.users.TouchLastLogin(ctx, c.UserID); err != nil {
		plog.From(ctx).Warn("更新最后登录时间失败", zap.Error(err))
	}
	if c.Audience == authn.AudiencePublic && s.observer != nil {
		s.observer.NoteLogin(ctx, c.UserID)
	}
	return Tokens{
		AccessToken:    access,
		ExpiresIn:      expiresIn,
		UserID:         c.UserID,
		Refresh:        refresh,
		RefreshExpires: rec.AbsExp,
	}, nil
}

func (s *Service) dropSecondFactor(ctx context.Context, hash string) {
	if _, err := s.sessions.consumeSecondFactor(ctx, hash); err != nil {
		plog.From(ctx).Warn("作废两步验证凭证失败", zap.Error(err))
	}
}
