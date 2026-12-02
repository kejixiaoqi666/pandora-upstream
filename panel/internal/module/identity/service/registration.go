package service

import (
	"context"
	"crypto/subtle"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/identity/model"
	"github.com/aegispanel/aegis/internal/module/identity/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/aegispanel/aegis/internal/pkg/webhookevents"
	"github.com/google/uuid"
)

// StartRegistration 是注册第 1 步：校验注册策略与邀请码，签发注册令牌；需要验证邮箱时发验证码。
func (s *Service) StartRegistration(ctx context.Context, email, inviteCode, captchaToken string) (RegistrationStart, error) {
	start := time.Now()
	email = normalizeEmail(email)
	if !ValidEmail(email) || reservedEmail(email) {
		return RegistrationStart{}, errEmailInvalid()
	}
	cfg, err := s.settings.Signup(ctx)
	if err != nil {
		return RegistrationStart{}, err
	}
	policy, err := s.settings.RegistrationPolicy(ctx)
	if err != nil {
		return RegistrationStart{}, err
	}
	if policy.Mode == settingssvc.RegistrationClosed {
		return RegistrationStart{}, ErrRegistrationClosed
	}
	// 注册关着、或要验证邮箱而邮件暂停时先拒：只看设置（site-config 本就公开），不看邮箱存不存在，不占限额、不打第三方
	if policy.EmailVerification {
		paused, err := s.mailPaused(ctx)
		if err != nil {
			return RegistrationStart{}, err
		}
		if paused {
			return RegistrationStart{}, ErrRegistrationMailPaused
		}
	}
	// 先做本地的 IP 限额，再调第三方人机验证：被限的请求不再往外打一次 HTTP；人机验证失败的请求也计入限额
	if err := s.limitRegisterIP(ctx, cfg); err != nil {
		return RegistrationStart{}, err
	}
	if err := s.captcha.verify(ctx, cfg, captchaToken, captchaActionRegister); err != nil {
		return RegistrationStart{}, err
	}
	if err := checkEmailPolicy(cfg, email); err != nil {
		return RegistrationStart{}, err
	}
	inviteCode = strings.ToUpper(strings.TrimSpace(inviteCode))
	if len(inviteCode) > 32 {
		return RegistrationStart{}, ErrInviteInvalid
	}
	if err := s.limit(ctx, ruleRegisterEmail, email); err != nil {
		return RegistrationStart{}, err
	}
	if inviteCode != "" {
		if err := s.limit(ctx, ruleRegisterInvite, inviteCode); err != nil {
			return RegistrationStart{}, err
		}
	}
	token, err := newToken(registrationTokenBytes)
	if err != nil {
		return RegistrationStart{}, errs.Wrap(errs.Internal, err)
	}
	code, err := newNumericCode(verificationCodeDigits)
	if err != nil {
		return RegistrationStart{}, errs.Wrap(errs.Internal, err)
	}
	expiresAt := s.now().Add(registrationTTL)
	var taken bool
	if err = s.tx.Do(ctx, func(ctx context.Context) error {
		inviteCodeID, err := resolveInviteAtStart(ctx, s, policy, inviteCode)
		if err != nil {
			return err
		}
		existing, found, err := s.repo.UserByEmail(ctx, email)
		if err != nil {
			return err
		}
		if found {
			staff, err := s.isStaff(ctx, existing.ID)
			if err != nil {
				return err
			}
			if !staff {
				return ErrEmailTaken
			}
			// 管理员邮箱：照常签发注册令牌但不发验证码，与没注册过的邮箱看起来一样，不暴露管理账号
			taken = true
		}
		meta := reqmeta.From(ctx)
		sess := model.RegistrationSession{
			TokenHash: hashToken(token), Email: email, InviteCodeID: inviteCodeID,
			IPHash: s.ipHash(meta.IP), UserAgent: truncateToPtr(meta.UserAgent, 512),
			Status: RegistrationPending, ExpiresAt: expiresAt,
		}
		if err := s.repo.InsertRegistration(ctx, &sess); err != nil {
			return err
		}
		if !taken && policy.EmailVerification {
			// 同一邮箱此前没用掉的注册验证码一律作废，只认最新一条（与找回密码一致）。
			if err := s.repo.ExpireCodes(ctx, PurposeEmailVerify, s.targetHash(email)); err != nil {
				return err
			}
			if err := s.repo.InsertCode(ctx, &model.VerificationCode{
				Purpose: PurposeEmailVerify, TargetHash: s.targetHash(email),
				CodeHash: s.codeHash(code), MaxAttempts: registrationMaxAttempts, ExpiresAt: expiresAt,
			}); err != nil {
				return err
			}
			mailer, err := s.needMailer()
			if err != nil {
				return err
			}
			return mailer.SendToAddress(ctx, TemplateEmailVerify, email, map[string]string{
				"code": code, "minutes": strconv.Itoa(int(registrationTTL / time.Minute)),
			}, nil)
		}
		return nil
	}); err != nil {
		return RegistrationStart{}, err
	}
	padSince(ctx, start, startFloor)
	out := RegistrationStart{Token: token, ExpiresAt: expiresAt, VerificationRequired: policy.EmailVerification}
	if s.devMode && policy.EmailVerification && !taken {
		out.DevCode = code
	}
	return out, nil
}

// CompleteRegistration 是注册第 2 步：凭注册令牌与验证码建号。返回新用户。
// 开了邮箱验证时，试用在验证码核对通过、账号建成的同一事务里发放；试用不建订单，不计佣、不进收入。
func (s *Service) CompleteRegistration(ctx context.Context, token, code, password string) (User, error) {
	if err := validatePassword(password, false); err != nil {
		return User{}, err
	}
	token = strings.TrimSpace(token)
	if token == "" || len(token) > 128 {
		return User{}, ErrRegistrationExpired
	}
	if err := s.limit(ctx, ruleRegisterToken, token); err != nil {
		return User{}, err
	}
	// 先不加锁看一眼令牌：无效、已用或错满次数直接拒，不白算 Argon2；事务里照旧加锁复核。
	pre, ok, err := s.repo.RegistrationByToken(ctx, hashToken(token))
	if err != nil {
		return User{}, err
	}
	if !ok || pre.Status != RegistrationPending || pre.Attempts >= registrationMaxAttempts {
		return User{}, ErrRegistrationExpired
	}
	release, err := s.hasher.acquire(ctx, authn.AudiencePublic)
	if err != nil {
		return User{}, err
	}
	phc, err := hashPHC(password)
	release()
	if err != nil {
		return User{}, errs.Wrap(errs.Internal, err)
	}
	var rejected bool
	var out User
	var codeRow *model.VerificationCode
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		policy, err := s.settings.RegistrationPolicy(ctx)
		if err != nil {
			return err
		}
		if policy.Mode == settingssvc.RegistrationClosed {
			return ErrRegistrationClosed
		}
		cfg, err := s.settings.Signup(ctx)
		if err != nil {
			return err
		}
		sess, ok, err := s.repo.LockRegistrationByToken(ctx, hashToken(token))
		if err != nil {
			return err
		}
		if !ok || sess.Status != RegistrationPending || sess.Attempts >= registrationMaxAttempts {
			return ErrRegistrationExpired
		}
		if err := checkEmailPolicy(cfg, sess.Email); err != nil {
			return err
		}
		if policy.Mode == settingssvc.RegistrationInviteOnly && sess.InviteCodeID == nil {
			return ErrInviteRequired
		}
		var inv model.InviteCode
		if sess.InviteCodeID != nil {
			inv, ok, err = s.repo.LockUsableInvite(ctx, *sess.InviteCodeID)
			if err != nil {
				return err
			}
			if !ok {
				return ErrInviteInvalid
			}
		}
		if policy.EmailVerification {
			if !validNumericCode(code, verificationCodeDigits) {
				return incRegReject(ctx, s, sess.ID, &rejected)
			}
			target := s.targetHash(sess.Email)
			vc, hit, err := s.repo.LockLatestCode(ctx, PurposeEmailVerify, target)
			if err != nil {
				return err
			}
			if !hit || vc.Attempts >= vc.MaxAttempts {
				return incRegReject(ctx, s, sess.ID, &rejected)
			}
			if subtle.ConstantTimeCompare(vc.CodeHash, s.codeHash(code)) != 1 {
				// 验错累加这条码的次数，满 max_attempts 作废
				if err := s.repo.IncCodeAttempts(ctx, vc.ID); err != nil {
					return err
				}
				if vc.Attempts+1 >= vc.MaxAttempts {
					if err := s.repo.ExpireCodes(ctx, PurposeEmailVerify, target); err != nil {
						return err
					}
				}
				return incRegReject(ctx, s, sess.ID, &rejected)
			}
			codeRow = &vc
		}
		now := s.now()
		if existing, found, err := s.repo.UserByEmail(ctx, sess.Email); err != nil {
			return err
		} else if found {
			// 第 1 步之后别人先注册了这个邮箱；管理员邮箱（第 1 步就没发码，验证码关着时才走到这里）回过期，不暴露管理账号
			staff, err := s.isStaff(ctx, existing.ID)
			if err != nil {
				return err
			}
			if staff {
				return ErrRegistrationExpired
			}
			return ErrEmailTaken
		}
		u := model.User{Email: sess.Email, Status: StatusActive}
		if policy.EmailVerification {
			u.EmailVerifiedAt = &now
		}
		if err := s.repo.InsertUser(ctx, &u); err != nil {
			if errors.Is(err, repo.ErrDuplicate) {
				return ErrEmailTaken
			}
			return err
		}
		if err := s.markReregistered(ctx, u.ID, u.Email); err != nil {
			return err
		}
		if err := s.repo.UpsertPassword(ctx, u.ID, phc); err != nil {
			return err
		}
		if codeRow != nil {
			if err := s.repo.ConsumeCode(ctx, codeRow.ID); err != nil {
				return err
			}
		}
		if err := s.repo.ConsumeRegistration(ctx, sess.ID); err != nil {
			return err
		}
		if sess.InviteCodeID != nil {
			if inv.OwnerUserID != nil && *inv.OwnerUserID == u.ID {
				return ErrInviteInvalid
			}
			if inv.OwnerUserID != nil {
				if err := s.repo.InsertReferral(ctx, &model.Referral{
					RefereeUserID: u.ID, ReferrerUserID: *inv.OwnerUserID, InviteCodeID: &inv.ID,
					Channel: inv.Channel, Campaign: inv.Campaign,
				}); err != nil {
					return err
				}
			}
			singleUse := personalCodeSingleUse(cfg) && inv.OwnerUserID != nil
			ok, err := s.repo.ConsumeInvite(ctx, inv.ID, singleUse)
			if err != nil {
				return err
			}
			if !ok {
				return ErrInviteInvalid
			}
		}
		if cfg.TrialHours > 0 && cfg.TrialPlanID != nil {
			g, err := s.needTrials()
			if err != nil {
				return err
			}
			if err := g.GrantSignupTrial(ctx, u.ID, *cfg.TrialPlanID, cfg.TrialHours); err != nil {
				return err
			}
		}
		if err := s.writeSelfAudit(ctx, u.ID, auditsvc.Event{Action: ActionRegistered}); err != nil {
			return err
		}
		if err := webhookevents.Emit(ctx, s.events, "user.registered", "user.registered:"+u.ID.String(), map[string]any{"event": "user.registered", "user_id": u.ID.String(), "email": u.Email}); err != nil {
			return err
		}
		out = User{ID: u.ID, Email: u.Email, Status: u.Status, CreatedAt: u.CreatedAt}
		return nil
	})
	if err != nil {
		return User{}, err
	}
	if rejected {
		return User{}, errCodeInvalid()
	}
	if s.sources != nil && out.ID != uuid.Nil {
		s.sources.NoteRegistration(ctx, out.ID)
	}
	return out, nil
}

func resolveInviteAtStart(ctx context.Context, s *Service, policy settingssvc.Registration, inviteCode string) (*uuid.UUID, error) {
	need := policy.Mode == settingssvc.RegistrationInviteOnly
	if need && inviteCode == "" {
		return nil, ErrInviteRequired
	}
	if inviteCode == "" {
		return nil, nil
	}
	inv, ok, err := s.repo.FindUsableInvite(ctx, inviteCode)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrInviteInvalid
	}
	return &inv.ID, nil
}

func incRegReject(ctx context.Context, s *Service, sessID uuid.UUID, rejected *bool) error {
	if err := s.repo.IncRegistrationAttempts(ctx, sessID); err != nil {
		return err
	}
	*rejected = true
	return nil
}

// truncateToPtr 把请求头里的文本清成合法 UTF-8、去掉 NUL，再按字节上限在字符边界截断；空串回 nil。
func truncateToPtr(s string, maxBytes int) *string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\x00", "")
	if len(s) > maxBytes {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	if s == "" {
		return nil
	}
	return &s
}

// RegistrationObserver 在注册成功后收到通知（防御中心记注册来源）；来源 IP 在 ctx 的请求信息里。
type RegistrationObserver interface {
	NoteRegistration(ctx context.Context, userID uuid.UUID)
}

// UseRegistrationObserver 接上注册观察者（可选）。
func (s *Service) UseRegistrationObserver(o RegistrationObserver) { s.sources = o }
