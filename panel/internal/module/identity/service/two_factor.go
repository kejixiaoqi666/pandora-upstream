package service

// 两步验证（批 7，用户 11-13 定）：账号自选开关，用户端与后台都能开；开了的账号口令（或邮件链接）对了之后
// 还要一次动态码或恢复码，由 auth 的登录流程经 VerifySecondFactor 调这里。
// 算法用 github.com/pquerna/otp（RFC 6238：SHA1、30 秒、6 位，前后各容一个时间片），不自己写。

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"image/png"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/identity/repo"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

const (
	totpPeriod        = 30
	totpSkew          = 1 // 前后各容一个时间片（手机时钟差 30 秒内）
	totpQRSize        = 240
	recoveryCodeCount = 10
	recoveryCodeLen   = 10 // 去掉分隔符后的字符数
	// recoveryAlphabet 去掉了容易看错的 0 1 i l o
	recoveryAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"
)

// 审计动作。
const (
	ActionTwoFactorEnabled      = "user.two_factor_enabled"
	ActionTwoFactorDisabled     = "user.two_factor_disabled"
	ActionTwoFactorReset        = "user.two_factor_reset"
	ActionTwoFactorRecoveryUsed = "user.two_factor_recovery_used"
	// ActionTwoFactorRecoveryRegenerated 是本人重新生成恢复码（旧的全部作废）。
	ActionTwoFactorRecoveryRegenerated = "user.two_factor_recovery_regenerated"
)

// 第二步验证的方式（auth 写进会话 amr）。
const (
	SecondFactorOTP      = "otp"
	SecondFactorRecovery = "recovery_code"
)

var (
	// ErrSecondFactorInvalid 是动态码或恢复码不对（含同一时间片的码用第二次）。
	ErrSecondFactorInvalid = errs.Invalid(map[string]string{"code": "动态码不正确或已用过"})
	// ErrTwoFactorNotEnabled 是这个账号没开两步验证。
	ErrTwoFactorNotEnabled = errs.Newf(errs.Conflict, "这个账号没有开启两步验证")
	errTwoFactorOn         = errs.Newf(errs.Conflict, "两步验证已经开启")
	errTwoFactorNoPending  = errs.Newf(errs.Conflict, "请先生成二维码并用验证器扫码")
)

// TwoFactorStatus 是「账号安全」里两步验证的现状。
type TwoFactorStatus struct {
	Enabled       bool
	EnabledAt     *time.Time
	RecoveryCodes int // 还没用的恢复码个数
}

// TwoFactorSetup 是开启第一步给前端的东西：二维码与手动输入的密钥（只在这一步给出）。
type TwoFactorSetup struct {
	Secret string
	URL    string // otpauth:// 地址
	QRPNG  string // data:image/png;base64,…
}

func totpAAD(userID uuid.UUID) []byte { return []byte("identity.user_totp:" + userID.String()) }

// TwoFactorEnabled 报告这个账号是否开着两步验证（auth 登录时判断要不要第二步）。
func (s *Service) TwoFactorEnabled(ctx context.Context, userID uuid.UUID) (bool, error) {
	row, ok, err := s.repo.TOTP(ctx, userID, false)
	if err != nil {
		return false, err
	}
	return ok && row.EnabledAt != nil, nil
}

// MyTwoFactor 返回当前登录账号的两步验证现状。
func (s *Service) MyTwoFactor(ctx context.Context) (TwoFactorStatus, error) {
	p, err := principal(ctx)
	if err != nil {
		return TwoFactorStatus{}, err
	}
	row, ok, err := s.repo.TOTP(ctx, p.UserID, false)
	if err != nil {
		return TwoFactorStatus{}, err
	}
	if !ok || row.EnabledAt == nil {
		return TwoFactorStatus{}, nil
	}
	left, err := s.repo.RecoveryCodesLeft(ctx, p.UserID)
	if err != nil {
		return TwoFactorStatus{}, err
	}
	return TwoFactorStatus{Enabled: true, EnabledAt: row.EnabledAt, RecoveryCodes: left}, nil
}

// BeginTwoFactor 生成一把待开启的密钥（覆盖上一次没完成的），返回二维码；已开启的回 409。
func (s *Service) BeginTwoFactor(ctx context.Context) (TwoFactorSetup, error) {
	p, err := principal(ctx)
	if err != nil {
		return TwoFactorSetup{}, err
	}
	u, found, err := s.repo.UserByID(ctx, p.UserID)
	if err != nil {
		return TwoFactorSetup{}, err
	}
	if !found {
		return TwoFactorSetup{}, errs.New(errs.Unauthorized)
	}
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer:      s.totpIssuer(ctx),
		AccountName: u.Email,
		Period:      totpPeriod,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
	if err != nil {
		return TwoFactorSetup{}, errs.Wrap(errs.Internal, err)
	}
	sealer, err := s.keys.Sealer()
	if err != nil {
		return TwoFactorSetup{}, errs.Wrap(errs.Internal, err)
	}
	enc, err := sealer.Seal([]byte(key.Secret()), totpAAD(p.UserID))
	if err != nil {
		return TwoFactorSetup{}, errs.Wrap(errs.Internal, err)
	}
	img, err := key.Image(totpQRSize, totpQRSize)
	if err != nil {
		return TwoFactorSetup{}, errs.Wrap(errs.Internal, err)
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return TwoFactorSetup{}, errs.Wrap(errs.Internal, err)
	}
	put, err := s.repo.PutPendingTOTP(ctx, p.UserID, enc)
	if err != nil {
		return TwoFactorSetup{}, err
	}
	if !put {
		return TwoFactorSetup{}, errTwoFactorOn
	}
	return TwoFactorSetup{
		Secret: key.Secret(),
		URL:    key.URL(),
		QRPNG:  "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()),
	}, nil
}

// EnableTwoFactor 用验证器上的第一个码确认开启，返回 10 个恢复码（明文只给这一次）；同时吊销本人其余会话、保留当前会话。
func (s *Service) EnableTwoFactor(ctx context.Context, code string) ([]string, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	codes, hashes, err := s.newRecoveryCodes(p.UserID)
	if err != nil {
		return nil, err
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		row, ok, err := s.repo.TOTP(ctx, p.UserID, true)
		if err != nil {
			return err
		}
		if ok && row.EnabledAt != nil {
			return errTwoFactorOn
		}
		if !ok {
			return errTwoFactorNoPending
		}
		step, ok, err := s.matchTOTP(row, code)
		if err != nil {
			return err
		}
		if !ok {
			return ErrSecondFactorInvalid
		}
		enabled, err := s.repo.EnableTOTP(ctx, p.UserID, step, hashes, s.now())
		if err != nil {
			return err
		}
		if !enabled {
			return errTwoFactorNoPending
		}
		// 吊销其余会话、保留当前这条（同用户端改密）：开启前已被人拿到的会话不能长期绕开第二步，
		// 它还能签快捷登录续出新会话。Redis 失败回 503，开启一起回滚。
		revoker, err := s.needRevoker()
		if err != nil {
			return err
		}
		if err := revoker.RevokeUser(ctx, p.UserID, p.SessionID); err != nil {
			return err
		}
		return s.writeAudit(ctx, auditsvc.Event{
			Action: ActionTwoFactorEnabled, ResourceType: ResourceUser, ResourceID: &p.UserID,
			Data: map[string]any{"recovery_codes": recoveryCodeCount},
		})
	})
	if err != nil {
		return nil, err
	}
	return codes, nil
}

// DisableTwoFactor 由本人关闭：要当前口令与一个动态码（或恢复码）。口令与码错共用改密的试错计数（15 分钟 5 次）。
func (s *Service) DisableTwoFactor(ctx context.Context, password, code string) error {
	p, err := principal(ctx)
	if err != nil {
		return err
	}
	if password == "" || strings.TrimSpace(code) == "" {
		return errs.Invalid(map[string]string{"password": "当前密码必填", "code": "动态码必填"}) //nolint:gosec // G101：键是字段名 password，值是报错文案，不是凭据
	}
	audience := p.Audience
	if audience == "" {
		audience = authn.AudiencePublic
	}
	if err := s.claimPasswordAttempt(ctx, p.UserID); err != nil {
		return err
	}
	if err := s.VerifyPassword(ctx, audience, p.UserID, password); err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			return errs.Invalid(map[string]string{"password": "当前密码不正确"}) //nolint:gosec // G101：键是字段名 password，值是报错文案，不是凭据
		}
		return err
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if _, err := s.verifySecondFactorTx(ctx, p.UserID, code); err != nil {
			return err
		}
		if _, err := s.repo.DeleteTOTP(ctx, p.UserID); err != nil {
			return err
		}
		return s.writeAudit(ctx, auditsvc.Event{
			Action: ActionTwoFactorDisabled, ResourceType: ResourceUser, ResourceID: &p.UserID,
		})
	})
	if err != nil {
		return err
	}
	s.clearPasswordAttempts(ctx, p.UserID)
	return nil
}

// RegenerateRecoveryCodes 由本人重新生成恢复码（用户端设计 U9）：要当前口令与一个动态码（或一个恢复码，同关闭），
// 旧的 10 个（用过的、没用过的）全部作废，返回新的 10 个（明文只给这一次）。不吊销会话：换的是备用凭据，
// 密钥和口令都没变，能走到这一步的人本来就能关掉两步验证。口令与码错共用改密的试错计数（15 分钟 5 次）。
// 审计 user.two_factor_recovery_regenerated 记作废前还剩几个与新给几个。
func (s *Service) RegenerateRecoveryCodes(ctx context.Context, password, code string) ([]string, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if password == "" || strings.TrimSpace(code) == "" {
		return nil, errs.Invalid(map[string]string{"password": "当前密码必填", "code": "动态码必填"}) //nolint:gosec // G101：键是字段名 password，值是报错文案，不是凭据
	}
	audience := p.Audience
	if audience == "" {
		audience = authn.AudiencePublic
	}
	if err := s.claimPasswordAttempt(ctx, p.UserID); err != nil {
		return nil, err
	}
	if err := s.VerifyPassword(ctx, audience, p.UserID, password); err != nil {
		if errors.Is(err, ErrInvalidCredentials) {
			return nil, errs.Invalid(map[string]string{"password": "当前密码不正确"}) //nolint:gosec // G101：键是字段名 password，值是报错文案，不是凭据
		}
		return nil, err
	}
	codes, hashes, err := s.newRecoveryCodes(p.UserID)
	if err != nil {
		return nil, err
	}
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		// 先验码（锁住 user_totp 那一行；用的是恢复码时它在这里作废），再数剩下的、整批换掉
		if _, err := s.verifySecondFactorTx(ctx, p.UserID, code); err != nil {
			return err
		}
		left, err := s.repo.RecoveryCodesLeft(ctx, p.UserID)
		if err != nil {
			return err
		}
		if err := s.repo.ReplaceRecoveryCodes(ctx, p.UserID, hashes); err != nil {
			return err
		}
		return s.writeAudit(ctx, auditsvc.Event{
			Action: ActionTwoFactorRecoveryRegenerated, ResourceType: ResourceUser, ResourceID: &p.UserID,
			Data: map[string]any{"left_before": left, "recovery_codes": recoveryCodeCount},
		})
	})
	if err != nil {
		return nil, err
	}
	s.clearPasswordAttempts(ctx, p.UserID)
	return codes, nil
}

// AdminResetTwoFactor 是后台替用户关闭（手机和恢复码都丢了，用户 11-13 定）：原因选填，写审计；没开的回 409。
func (s *Service) AdminResetTwoFactor(ctx context.Context, userID uuid.UUID, reason string) error {
	reason, ok := optionalReason(reason)
	if !ok {
		return errReasonTooLong()
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		was, err := s.repo.DeleteTOTP(ctx, userID)
		if err != nil {
			return err
		}
		if !was {
			return ErrTwoFactorNotEnabled
		}
		data := map[string]any{}
		if reason != "" {
			data["reason"] = reason
		}
		return s.writeAudit(ctx, auditsvc.Event{
			Action: ActionTwoFactorReset, ResourceType: ResourceUser, ResourceID: &userID, Data: data,
		})
	})
}

// ResetTwoFactorLocal 是本机命令 pandora admin reset-2fa 用的：管理员自己丢了验证器时在服务器上关掉。
func (s *Service) ResetTwoFactorLocal(ctx context.Context, email string) (uuid.UUID, error) {
	u, err := s.FindByEmail(ctx, normalizeEmail(email))
	if err != nil {
		return uuid.Nil, err
	}
	return u.ID, s.AdminResetTwoFactor(ctx, u.ID, "服务器本机执行 pandora admin reset-2fa")
}

// VerifySecondFactor 校验登录第二步的动态码或恢复码，成功返回方式（SecondFactorOTP / SecondFactorRecovery）。
// 码错回 ErrSecondFactorInvalid，没开回 ErrTwoFactorNotEnabled；失败计数由调用方（auth 的登录失败计数）管。
func (s *Service) VerifySecondFactor(ctx context.Context, userID uuid.UUID, code string) (string, error) {
	var method string
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.verifySecondFactorTx(ctx, userID, code)
		method = m
		return err
	})
	return method, err
}

// verifySecondFactorTx 在调用方事务里锁住这一行再验：动态码按时间片只认一次，恢复码用掉即作废。
func (s *Service) verifySecondFactorTx(ctx context.Context, userID uuid.UUID, code string) (string, error) {
	row, ok, err := s.repo.TOTP(ctx, userID, true)
	if err != nil {
		return "", err
	}
	if !ok || row.EnabledAt == nil {
		return "", ErrTwoFactorNotEnabled
	}
	digits := strings.Map(dropSeparators, code)
	if len(digits) == int(otp.DigitsSix) && isDigits(digits) {
		step, ok, err := s.matchTOTP(row, digits)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", ErrSecondFactorInvalid
		}
		advanced, err := s.repo.AdvanceTOTPStep(ctx, userID, step)
		if err != nil {
			return "", err
		}
		if !advanced {
			return "", ErrSecondFactorInvalid // 这个时间片（或更新的）已经用过
		}
		return SecondFactorOTP, nil
	}
	rc := strings.ToLower(digits)
	if len(rc) != recoveryCodeLen {
		return "", ErrSecondFactorInvalid
	}
	used, err := s.repo.UseRecoveryCode(ctx, userID, s.recoveryHash(userID, rc), s.now())
	if err != nil {
		return "", err
	}
	if !used {
		return "", ErrSecondFactorInvalid
	}
	left, err := s.repo.RecoveryCodesLeft(ctx, userID)
	if err != nil {
		return "", err
	}
	if err := s.writeAudit(ctx, auditsvc.Event{
		Action: ActionTwoFactorRecoveryUsed, ResourceType: ResourceUser, ResourceID: &userID,
		Data: map[string]any{"left": left},
	}); err != nil {
		return "", err
	}
	return SecondFactorRecovery, nil
}

// matchTOTP 解封密钥，在 now 前后 totpSkew 个时间片里找与 code 一致的那一片；找到返回时间片号。
// 比较用常量时间，不暴露差几位。
func (s *Service) matchTOTP(row repo.TOTPRow, code string) (int64, bool, error) {
	code = strings.Map(dropSeparators, code)
	if len(code) != int(otp.DigitsSix) || !isDigits(code) {
		return 0, false, nil
	}
	sealer, err := s.keys.Sealer()
	if err != nil {
		return 0, false, errs.Wrap(errs.Internal, err)
	}
	secret, err := sealer.Open(row.SecretEnc, totpAAD(row.UserID))
	if err != nil {
		return 0, false, errs.Wrap(errs.Internal, err)
	}
	now := s.now()
	cur := now.Unix() / totpPeriod
	for d := -totpSkew; d <= totpSkew; d++ {
		step := cur + int64(d)
		want, err := totp.GenerateCodeCustom(string(secret), time.Unix(step*totpPeriod, 0), totp.ValidateOpts{
			Period: totpPeriod, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
		})
		if err != nil {
			return 0, false, errs.Wrap(errs.Internal, err)
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return step, true, nil
		}
	}
	return 0, false, nil
}

// newRecoveryCodes 生成 10 个恢复码：明文按「xxxxx-xxxxx」给用户，库里只存 HMAC。
func (s *Service) newRecoveryCodes(userID uuid.UUID) ([]string, [][]byte, error) {
	codes := make([]string, 0, recoveryCodeCount)
	hashes := make([][]byte, 0, recoveryCodeCount)
	seen := map[string]bool{}
	for len(codes) < recoveryCodeCount {
		raw := make([]byte, recoveryCodeLen)
		if _, err := rand.Read(raw); err != nil {
			return nil, nil, errs.Wrap(errs.Internal, err)
		}
		b := make([]byte, 0, recoveryCodeLen)
		for _, v := range raw {
			// 丢掉凑不满整轮的高位取值，避免取模偏向字母表前面几个字符
			if int(v) < 256-256%len(recoveryAlphabet) {
				b = append(b, recoveryAlphabet[int(v)%len(recoveryAlphabet)])
			}
		}
		if len(b) < recoveryCodeLen {
			continue
		}
		c := string(b)
		if seen[c] {
			continue
		}
		seen[c] = true
		codes = append(codes, c[:5]+"-"+c[5:])
		hashes = append(hashes, s.recoveryHash(userID, c))
	}
	return codes, hashes, nil
}

func (s *Service) recoveryHash(userID uuid.UUID, code string) []byte {
	return s.keys.HMAC(crypto.InfoHMACIdentity, []byte("totp-recovery:"+userID.String()+":"+code))
}

// totpIssuer 是验证器 App 里显示的站名：取主域名的主机名，取不到用产品名。
func (s *Service) totpIssuer(ctx context.Context) string {
	for _, a := range s.settings.SiteURLAliases(ctx) {
		if u, err := url.Parse(a); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	return "Pandora"
}

func dropSeparators(r rune) rune {
	if r == ' ' || r == '-' {
		return -1
	}
	return r
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}
