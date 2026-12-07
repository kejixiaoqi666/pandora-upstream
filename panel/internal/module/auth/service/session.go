package service

import (
	"context"
	"crypto/subtle"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// principal 从 ctx 取指定域的登录主体；未登录或域不符时返回 errSessionInvalid。
func principal(ctx context.Context, aud string) (authn.Principal, error) {
	p, ok := authn.From(ctx)
	if !ok || p.Audience != aud {
		return authn.Principal{}, errSessionInvalid
	}
	return p, nil
}

// sameHash 常量时间比较两个哈希串是否相同。
func sameHash(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func sessionResourceID(sid string) (*uuid.UUID, error) {
	id, err := uuid.Parse(sid)
	if err != nil {
		return nil, err
	}
	return &id, nil
}

// Authenticate 校验 Bearer 访问令牌并返回请求主体（中间件调用）。
func (s *Service) Authenticate(ctx context.Context, audience, bearer string) (authn.Principal, error) {
	iss := s.issuer(audience)
	if iss == nil {
		return authn.Principal{}, errs.Newf(errs.Internal, "未知的登录域")
	}
	now := s.now()
	claims, err := iss.Verify(bearer, now)
	if err != nil {
		return authn.Principal{}, errSessionInvalid
	}
	uid, err := uuid.Parse(claims.Subject)
	if err != nil {
		return authn.Principal{}, errSessionInvalid
	}
	if _, err := uuid.Parse(claims.SessionID); err != nil {
		return authn.Principal{}, errSessionInvalid
	}
	// 不按引擎的域比较：主体的域取会话自己记的域，跨域由 DomainGuard 拦
	st, ok, err := s.sessions.check(ctx, claims.SessionID, uid, "", now, s.idleTimeout(authn.AudienceAdmin))
	if err != nil {
		return authn.Principal{}, errs.Wrap(errs.Unavailable, err)
	}
	if !ok {
		return authn.Principal{}, errSessionInvalid
	}
	return authn.Principal{
		UserID:    uid,
		SessionID: claims.SessionID,
		Audience:  st.Audience,
		AMR:       st.AMR,
		ExpiresAt: claims.ExpiresAt.Time,
	}, nil
}

// Refresh 用 refresh cookie 换新 access；必要时轮换 refresh。
func (s *Service) Refresh(ctx context.Context, audience, raw string) (Tokens, error) {
	if s.issuer(audience) == nil {
		return Tokens{}, errs.Newf(errs.Internal, "未知的登录域")
	}
	sid, gen, secret, ok := parseRefresh(raw)
	if !ok {
		return Tokens{}, errSessionInvalid
	}
	h := hashSecret(secret)

	for round := 0; round < 2; round++ {
		now := s.now()
		st, found, err := s.sessions.readRefresh(ctx, sid)
		if err != nil {
			return Tokens{}, errs.Wrap(errs.Unavailable, err)
		}
		if !found || st.Audience != audience {
			return Tokens{}, errSessionInvalid
		}
		// 不是本服务给这条会话签发的值只回 401，不吊销（sid 不保密，乱拼的值不能踢掉别人的会话）
		if !s.refreshAuthentic(sid, st.RTSeed, gen, secret) {
			return Tokens{}, errSessionInvalid
		}

		// 轮换写进去的是下一代；宽限内拿上一代来，重算出的正是当前那一枚
		next := s.refreshSecret(sid, st.RTSeed, gen+1)
		var mode string
		if sameHash(h, st.RTCur) {
			mode = refreshModeRotate
		} else if st.RTPrev != "" && sameHash(h, st.RTPrev) {
			if now.Sub(st.RTRotatedAt) > refreshGrace {
				// 上一枚 refresh 在宽限外又被用：判为重放，吊销整条会话
				return Tokens{}, s.refreshReused(ctx, sid, st.UserID, audience)
			}
			mode = refreshModeGrace
		} else {
			// 真是这条会话签发过的旧代，却既不是当前也不是上一代：会话已被别人往前轮换过（偷到 cookie 的人连换两次），判重放
			return Tokens{}, s.refreshReused(ctx, sid, st.UserID, audience)
		}

		if audience == authn.AudienceAdmin {
			// 兜底：取消管理员或停用账号时的吊销万一漏了（如提交后补扫失败），续期这一步也不放行，最坏窗口是一个 access 寿命
			ok, err := s.stillAdmin(ctx, st.UserID)
			if err != nil {
				return Tokens{}, err
			}
			if !ok {
				if _, err := s.sessions.revokeOne(ctx, sid, st.UserID, audience); err != nil {
					return Tokens{}, errs.Wrap(errs.Unavailable, err)
				}
				return Tokens{}, errSessionInvalid
			}
		}

		status, ss, err := s.sessions.rotate(ctx, sid, st.UserID, audience, now, s.idleTimeout(audience), mode, h, hashSecret(next))
		if err != nil {
			return Tokens{}, errs.Wrap(errs.Unavailable, err)
		}
		if status == rotateConflict {
			continue
		}
		if status == rotateInvalid {
			return Tokens{}, errSessionInvalid
		}
		access, exp, err := s.issueAccess(audience, st.UserID, sid, ss.AMR, now)
		if err != nil {
			return Tokens{}, err
		}
		tok := Tokens{
			AccessToken:    access,
			ExpiresIn:      exp,
			UserID:         st.UserID,
			RefreshExpires: ss.AbsExp,
		}
		// 宽限内不改任何状态，只把当前那一枚再发一遍：轮换的响应没送到浏览器（关页、F5、断网、前端超时放弃）时，
		// 它拿回的就是服务端记着的 rt_cur，不会过了宽限被判重放；晚到的旧请求也不会把别人手里那枚换掉。
		// 宽限分支里两者只在换过主密钥后才可能不等：那时不发 cookie，浏览器留着上一代，过了宽限按重放处理，不泄漏任何值。
		if mode == refreshModeRotate || sameHash(hashSecret(next), st.RTCur) {
			tok.Refresh = formatRefresh(sid, gen+1, next)
		}
		return tok, nil
	}
	return Tokens{}, errs.Newf(errs.Conflict, "登录状态正在刷新，请稍后重试")
}

// refreshReused 处理 refresh 重放：吊销会话并写 anonymous 的 session.refresh_reuse 审计，返回 401。
func (s *Service) refreshReused(ctx context.Context, sid string, uid uuid.UUID, audience string) error {
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		if _, err := s.sessions.revokeOne(ctx, sid, uid, audience); err != nil {
			return errs.Wrap(errs.Unavailable, err)
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       "session.refresh_reuse",
			ResourceType: "user",
			ResourceID:   &uid,
			Outcome:      auditsvc.OutcomeDenied,
			Data:         map[string]any{"audience": audience, "session_id": sid},
		})
	})
	if err != nil {
		return err
	}
	return errSessionInvalid
}

// Logout 吊销会话；找不到会话也视为成功（幂等）。
func (s *Service) Logout(ctx context.Context, audience, rawRefresh string) error {
	if p, ok := authn.From(ctx); ok && p.Audience == audience {
		return s.tx.Do(ctx, func(ctx context.Context) error {
			revoked, err := s.sessions.revokeOne(ctx, p.SessionID, p.UserID, audience)
			if err != nil {
				return errs.Wrap(errs.Unavailable, err)
			}
			if !revoked {
				return nil
			}
			sid, err := sessionResourceID(p.SessionID)
			if err != nil {
				return nil
			}
			return s.audit.Write(ctx, auditsvc.Event{
				Action:       "user.logout",
				ResourceType: "session",
				ResourceID:   sid,
			})
		})
	}

	if rawRefresh == "" {
		return nil
	}
	sid, gen, secret, ok := parseRefresh(rawRefresh)
	if !ok {
		return nil
	}
	st, found, err := s.sessions.readRefresh(ctx, sid)
	if err != nil {
		return errs.Wrap(errs.Unavailable, err)
	}
	if !found || st.Audience != audience {
		return nil
	}
	// 本会话签发过的任一代都能退出（含被换下的旧代）：会话被盗后用户点退出，攻击者那条也一起结束
	if !s.refreshAuthentic(sid, st.RTSeed, gen, secret) {
		return nil
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		revoked, err := s.sessions.revokeOne(ctx, sid, st.UserID, audience)
		if err != nil {
			return errs.Wrap(errs.Unavailable, err)
		}
		if !revoked {
			return nil
		}
		resID, err := sessionResourceID(sid)
		if err != nil {
			return nil
		}
		actor := st.UserID
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       "user.logout",
			ResourceType: "session",
			ResourceID:   resID,
			ActorID:      &actor,
			Audience:     audience,
		})
	})
}

// ListSessions 返回用户端当前用户的有效会话列表（最多 50 条）。
func (s *Service) ListSessions(ctx context.Context) ([]SessionInfo, error) {
	p, err := principal(ctx, authn.AudiencePublic)
	if err != nil {
		return nil, err
	}
	recs, err := s.sessions.list(ctx, p.UserID, authn.AudiencePublic, s.now())
	if err != nil {
		return nil, errs.Wrap(errs.Unavailable, err)
	}
	if len(recs) > 50 {
		recs = recs[:50]
	}
	out := make([]SessionInfo, 0, len(recs))
	for _, rec := range recs {
		out = append(out, SessionInfo{
			ID:         rec.ID,
			Current:    rec.ID == p.SessionID,
			UserAgent:  rec.UserAgent,
			CreatedAt:  rec.CreatedAt,
			LastSeenAt: rec.LastSeen,
			ExpiresAt:  rec.AbsExp,
		})
	}
	return out, nil
}

// SessionsOf 返回某个用户端账号的有效会话（最多 50 条，不看登录主体）。分销中心看挂靠账号的登录设备用，调用方先核对归属。
func (s *Service) SessionsOf(ctx context.Context, userID uuid.UUID) ([]SessionInfo, error) {
	recs, err := s.sessions.list(ctx, userID, authn.AudiencePublic, s.now())
	if err != nil {
		return nil, errs.Wrap(errs.Unavailable, err)
	}
	if len(recs) > 50 {
		recs = recs[:50]
	}
	out := make([]SessionInfo, 0, len(recs))
	for _, rec := range recs {
		out = append(out, SessionInfo{ID: rec.ID, UserAgent: rec.UserAgent, CreatedAt: rec.CreatedAt, LastSeenAt: rec.LastSeen, ExpiresAt: rec.AbsExp})
	}
	return out, nil
}

// RevokeSession 用户端用户踢掉自己的一条会话（不能踢当前会话）。
func (s *Service) RevokeSession(ctx context.Context, sid string) error {
	p, err := principal(ctx, authn.AudiencePublic)
	if err != nil {
		return err
	}
	target, err := uuid.Parse(sid)
	if err != nil {
		return errs.New(errs.NotFound)
	}
	if sid == p.SessionID {
		return errs.Newf(errs.ValidationFailed, "这是你当前正在使用的会话。要退出当前设备请直接点退出登录")
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		revoked, err := s.sessions.revokeOne(ctx, sid, p.UserID, authn.AudiencePublic)
		if err != nil {
			return errs.Wrap(errs.Unavailable, err)
		}
		if !revoked {
			return errs.New(errs.NotFound)
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       "session.revoked_by_user",
			ResourceType: "session",
			ResourceID:   &target,
			Data:         map[string]any{"reason": "user_revoked"},
		})
	})
}

// RevokeOtherSessions 是用户端「登出其他设备」：吊销本人在用户端的其余会话、保留当前这条，并推进凭据纪元
// （被吊销的会话签出的快捷登录链接随父会话一起失效；保留的会话改到新纪元，照常可用）。后台会话不动：后台账号
// 登不进用户端，用户端的人也不该借这个按钮把后台登出。与改密等同走 revokeSessions，提交后再补扫一遍。
// 返回事务里吊销了几条（补扫的不计）；一条都没有也写审计，原样回 0。
// 审计 session.revoked_others_by_user 只记条数，不记会话号与设备。
func (s *Service) RevokeOtherSessions(ctx context.Context) (int, error) {
	p, err := principal(ctx, authn.AudiencePublic)
	if err != nil {
		return 0, err
	}
	var n int
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		var err error
		if n, err = s.revokeSessions(ctx, p.UserID, p.SessionID, revokePublic); err != nil {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionSessionsRevokedOthers,
			ResourceType: "user",
			ResourceID:   &p.UserID,
			Data:         map[string]any{"revoked": n},
		})
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ActionSessionsRevokedOthers 是「登出其他设备」的审计动作。
const ActionSessionsRevokedOthers = "session.revoked_others_by_user"

// IssueQuickLogin 为当前用户端会话签发一次性快捷登录链接。
func (s *Service) IssueQuickLogin(ctx context.Context) (QuickLoginLink, error) {
	p, err := principal(ctx, authn.AudiencePublic)
	if err != nil {
		return QuickLoginLink{}, err
	}
	token, err := newSecret()
	if err != nil {
		return QuickLoginLink{}, errs.Wrap(errs.Internal, err)
	}
	now := s.now()
	ok, err := s.sessions.issueQuickLogin(ctx, p.SessionID, p.UserID, hashSecret(token), quickLoginTTL)
	if err != nil {
		return QuickLoginLink{}, errs.Wrap(errs.Unavailable, err)
	}
	if !ok {
		return QuickLoginLink{}, errs.Newf(errs.Unauthorized, "当前登录状态无法签发快捷登录链接")
	}
	return QuickLoginLink{
		Token:     token,
		ExpiresAt: now.Add(quickLoginTTL),
		ExpiresIn: int(quickLoginTTL / time.Second),
	}, nil
}

// AdminProfile 返回后台当前登录用户的资料。
func (s *Service) AdminProfile(ctx context.Context) (AdminProfile, error) {
	p, err := principal(ctx, authn.AudienceAdmin)
	if err != nil {
		return AdminProfile{}, err
	}
	u, err := s.users.Profile(ctx, p.UserID)
	if err != nil {
		if c := errs.As(err).Code; c == errs.NotFound || c == errs.Unauthorized {
			return AdminProfile{}, errSessionInvalid
		}
		return AdminProfile{}, err
	}
	return AdminProfile{
		UserID:      p.UserID,
		Email:       u.Email,
		DisplayName: u.DisplayName,
	}, nil
}
