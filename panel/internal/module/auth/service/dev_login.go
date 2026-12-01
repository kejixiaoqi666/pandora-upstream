//go:build dev

package service

// 开发构建专用（-tags dev，正式构建与发布包里没有这个文件）：不验口令，直接以某个已有账号建会话，
// 给 orb 里的 agent 与本机开发一键登录用（app 的 /__dev/login，见 .agents/skills/dev-server）。
// 会话与正常登录走同一套：凭据纪元、Redis 会话、refresh cookie、访问令牌、审计（auth.dev_login），只是 amr 记 dev_login。

import (
	"context"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

const amrDevLogin = "dev_login"

// DevLogin 以邮箱对应的账号建一个 audience 域的会话（不验口令、不过两步验证）。
// 账号要存在且 active；后台只给管理员、用户端只给非管理员（与口令登录同口径），不符的如实回 409，开发时好查。
func (s *Service) DevLogin(ctx context.Context, audience, email string) (Tokens, error) {
	if s.issuer(audience) == nil {
		return Tokens{}, errs.Newf(errs.BadRequest, "未知的登录域")
	}
	u, err := s.users.FindByEmail(ctx, normalizeEmail(email))
	if err != nil {
		return Tokens{}, err
	}
	if u.Status != UserStatusActive {
		return Tokens{}, errs.Newf(errs.Conflict, "账号不是 active（"+u.Status+"）")
	}
	admin, err := s.store.IsAdmin(ctx, u.ID)
	if err != nil {
		return Tokens{}, errs.Wrap(errs.Internal, err)
	}
	if audience == authn.AudienceAdmin && !admin {
		return Tokens{}, errs.Newf(errs.Conflict, u.Email+" 不是管理员，进不了后台")
	}
	if audience == authn.AudiencePublic && admin {
		return Tokens{}, errs.Newf(errs.Conflict, u.Email+" 是管理员，用户端不让管理账号登录")
	}

	now := s.now()
	epoch, err := s.sessions.epoch(ctx, u.ID)
	if err != nil {
		return Tokens{}, errs.Wrap(errs.Unavailable, err)
	}
	rec, refresh, err := s.newSession(ctx, u.ID, audience, []string{amrDevLogin}, epoch, now)
	if err != nil {
		return Tokens{}, err
	}
	access, expiresIn, err := s.issueAccess(audience, u.ID, rec.ID, rec.AMR, now)
	if err != nil {
		return Tokens{}, err
	}
	actx := authn.With(ctx, authn.Principal{UserID: u.ID, SessionID: rec.ID, Audience: audience, AMR: rec.AMR})
	if err := s.tx.Do(actx, func(ctx context.Context) error {
		sid := uuid.MustParse(rec.ID)
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action:       "auth.dev_login",
			ResourceType: "session",
			ResourceID:   &sid,
			Data:         map[string]any{"auth_method": amrDevLogin},
		}); err != nil {
			return err
		}
		ok, err := s.sessions.create(ctx, rec, now)
		if err != nil {
			return errs.Wrap(errs.Unavailable, err)
		}
		if !ok {
			return errs.Newf(errs.Conflict, "建会话时账号的凭据纪元变了（刚改过口令或被停用），再试一次")
		}
		return nil
	}); err != nil {
		return Tokens{}, err
	}
	return Tokens{
		AccessToken:    access,
		ExpiresIn:      expiresIn,
		UserID:         u.ID,
		Refresh:        refresh,
		RefreshExpires: rec.AbsExp,
	}, nil
}
