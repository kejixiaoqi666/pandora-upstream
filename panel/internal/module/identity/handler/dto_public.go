package handler

import (
	"encoding/json"
	"time"

	"github.com/aegispanel/aegis/internal/module/identity/service"
)

// 注册第 1 步。
type registerStartRequest struct {
	Email        string `json:"email" binding:"max=320"`
	InviteCode   string `json:"invite_code" binding:"max=64"`
	CaptchaToken string `json:"captcha_token" binding:"max=4096"`
}

type registerStartResponse struct {
	RegistrationToken    string `json:"registration_token"`
	VerificationRequired bool   `json:"verification_required"`
	ExpiresAt            string `json:"expires_at"` // RFC3339 UTC
	Message              string `json:"message"`
	DevCode              string `json:"dev_code,omitempty"`
}

// 注册第 2 步。
type registerCompleteRequest struct {
	RegistrationToken string `json:"registration_token" binding:"max=256"`
	Code              string `json:"code" binding:"max=16"`
	Password          string `json:"password" binding:"max=1024"`
	// Source 是访客第一次落地时带来的来源（用户端存的），没有就不传。客户端自报、不可信：
	// 整块解不开或某一项格式不对都只记为空、不挡注册，所以这里收原始 JSON、不加 binding 长度校验（请求体总上限照旧）
	Source json.RawMessage `json:"source"`
}

// signupSourceRequest 是注册来源：来路网站的主机名、链接上的渠道标记与邀请码、落地时刻（RFC3339）。
type signupSourceRequest struct {
	ReferrerHost string `json:"referrer_host"`
	Channel      string `json:"channel"`
	InviteCode   string `json:"invite_code"`
	LandedAt     string `json:"landed_at"`
}

// signupSource 宽松地解出注册来源：解不开的整块、解不开的时刻都当没有，各项格式由 service 再核。
func signupSource(raw json.RawMessage) service.SignupSource {
	var r signupSourceRequest
	if len(raw) == 0 || json.Unmarshal(raw, &r) != nil {
		return service.SignupSource{}
	}
	out := service.SignupSource{ReferrerHost: r.ReferrerHost, Channel: r.Channel, InviteCode: r.InviteCode}
	if at, err := time.Parse(time.RFC3339Nano, r.LandedAt); err == nil {
		out.LandedAt = &at
	}
	return out
}

type registerCompleteResponse struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
}

// 找回密码第 1 步。
type passwordResetStartRequest struct {
	Email        string `json:"email" binding:"max=320"`
	CaptchaToken string `json:"captcha_token" binding:"max=4096"`
}

type passwordResetStartResponse struct {
	ExpiresAt string `json:"expires_at"` // RFC3339 UTC
	Message   string `json:"message"`
	DevCode   string `json:"dev_code,omitempty"`
}

// 找回密码第 2 步。
type passwordResetCompleteRequest struct {
	Email       string `json:"email" binding:"max=320"`
	Code        string `json:"code" binding:"max=16"`
	NewPassword string `json:"new_password" binding:"max=1024"`
}

type pubOKResponse struct {
	OK bool `json:"ok"`
}

// meResponse 是用户端 /me。
type meResponse struct {
	UserID      string  `json:"user_id"`
	Email       string  `json:"email"`
	DisplayName *string `json:"display_name"`
	Status      string  `json:"status"`
	CreatedAt   string  `json:"created_at"` // RFC3339 UTC
	// 同意《安全使用协议》的时间（RFC3339 UTC）；null = 还没同意，用户端先显示协议页
	TermsAcceptedAt *string `json:"terms_accepted_at"`
}

// 改密（用户端与后台共用请求，响应分开）。
type changePasswordRequest struct {
	OldPassword string `json:"old_password" binding:"max=1024"`
	NewPassword string `json:"new_password" binding:"max=1024"`
}

type changePasswordPublicResponse struct {
	OK bool `json:"ok"`
}

// 我的邀请。
type inviteResponse struct {
	Code      string    `json:"code"`
	Invited   int       `json:"invited"`
	MaxUses   *int      `json:"max_uses"`
	CreatedAt time.Time `json:"created_at"`
}

type inviteeResponse struct {
	Email    string    `json:"email"`
	BoundAt  time.Time `json:"bound_at"`
	RiskFlag string    `json:"risk_flag"`
}

// 我的一个邀请码（用户端邀请页的列表）。
type inviteCodeResponse struct {
	Code      string    `json:"code"`
	Status    string    `json:"status"`
	Invited   int       `json:"invited"`
	Visits    int64     `json:"visits"`
	MaxUses   *int      `json:"max_uses"`
	CreatedAt time.Time `json:"created_at"`
}

func inviteCodeFrom(v service.InviteCodeView) inviteCodeResponse {
	return inviteCodeResponse{
		Code:      v.Code,
		Status:    v.Status,
		Invited:   v.Invited,
		Visits:    v.Visits,
		MaxUses:   v.MaxUses,
		CreatedAt: v.CreatedAt.UTC(),
	}
}

type myInviteResponse struct {
	Invite    inviteResponse       `json:"invite"`
	Invitees  []inviteeResponse    `json:"invitees"`
	Codes     []inviteCodeResponse `json:"codes"`
	MaxCodes  int                  `json:"max_codes"`
	SingleUse bool                 `json:"single_use"`
}

const (
	msgRegisterStart = "若该邮箱可用于注册，验证码已发送"
	msgResetStart    = "若该邮箱已注册，验证码已发送"
)

func rfc3339UTC(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func rfc3339UTCPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := rfc3339UTC(*t)
	return &s
}

func myInviteFrom(inv service.Invite, invitees []service.Invitee, codes service.MyInviteCodes) myInviteResponse {
	out := myInviteResponse{
		Invite: inviteResponse{
			Code:      inv.Code,
			Invited:   inv.Invited,
			MaxUses:   inv.MaxUses,
			CreatedAt: inv.CreatedAt,
		},
		MaxCodes:  codes.MaxCodes,
		SingleUse: codes.SingleUse,
	}
	out.Invitees = make([]inviteeResponse, len(invitees))
	out.Codes = make([]inviteCodeResponse, len(codes.Codes))
	for i, v := range invitees {
		out.Invitees[i] = inviteeResponse{Email: v.Email, BoundAt: v.BoundAt, RiskFlag: v.RiskFlag}
	}
	for i, v := range codes.Codes {
		out.Codes[i] = inviteCodeFrom(v)
	}
	return out
}
