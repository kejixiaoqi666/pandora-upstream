package handler

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// 两步验证：用户端与后台共用「我的」五个接口（/me/two-factor…），后台另有替用户关闭。

type twoFactorStatusResponse struct {
	Enabled       bool    `json:"enabled"`
	EnabledAt     *string `json:"enabled_at"`
	RecoveryCodes int     `json:"recovery_codes"`
}

type twoFactorSetupResponse struct {
	Secret     string `json:"secret"`
	OTPAuthURL string `json:"otpauth_url"`
	QR         string `json:"qr"`
}

type twoFactorEnableRequest struct {
	Code string `json:"code" binding:"required,max=32"`
}

type twoFactorEnableResponse struct {
	RecoveryCodes []string `json:"recovery_codes"`
}

type twoFactorDisableRequest struct {
	Password string `json:"password" binding:"required,max=1024"`
	Code     string `json:"code" binding:"required,max=32"`
}

// twoFactorRegenerateRequest 与关闭同样要口令和一个动态码（或恢复码）。
type twoFactorRegenerateRequest = twoFactorDisableRequest

type twoFactorResetRequest struct {
	Reason string `json:"reason" binding:"max=2000"`
}

func (h *Handler) myTwoFactor(c *gin.Context) {
	st, err := h.svc.MyTwoFactor(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := twoFactorStatusResponse{Enabled: st.Enabled, RecoveryCodes: st.RecoveryCodes}
	if st.EnabledAt != nil {
		v := st.EnabledAt.UTC().Format(time.RFC3339)
		out.EnabledAt = &v
	}
	httpx.OK(c, out)
}

func (h *Handler) beginTwoFactor(c *gin.Context) {
	s, err := h.svc.BeginTwoFactor(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, twoFactorSetupResponse{Secret: s.Secret, OTPAuthURL: s.URL, QR: s.QRPNG})
}

func (h *Handler) enableTwoFactor(c *gin.Context) {
	var req twoFactorEnableRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	codes, err := h.svc.EnableTwoFactor(c.Request.Context(), req.Code)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, twoFactorEnableResponse{RecoveryCodes: codes})
}

func (h *Handler) disableTwoFactor(c *gin.Context) {
	var req twoFactorDisableRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.DisableTwoFactor(c.Request.Context(), req.Password, req.Code); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, pubOKResponse{OK: true})
}

// regenerateRecoveryCodes 重新生成恢复码：旧的全部作废，回新的 10 个（明文只给这一次）。
func (h *Handler) regenerateRecoveryCodes(c *gin.Context) {
	var req twoFactorRegenerateRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	codes, err := h.svc.RegenerateRecoveryCodes(c.Request.Context(), req.Password, req.Code)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, twoFactorEnableResponse{RecoveryCodes: codes})
}

func (h *Handler) resetUserTwoFactor(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req twoFactorResetRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.AdminResetTwoFactor(c.Request.Context(), id, req.Reason); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, admOKResponse{OK: true})
}

// registerTwoFactorMe 在两个引擎上挂「我的」两步验证接口；写接口与改密共用按账号、按 IP 的限流。
func (h *Handler) registerTwoFactorMe(v1 *gin.RouterGroup, requireAuth gin.HandlerFunc) {
	v1.GET("/me/two-factor", requireAuth, h.myTwoFactor)
	v1.POST("/me/two-factor/setup", requireAuth, h.mePasswordLimit(), h.beginTwoFactor)
	v1.POST("/me/two-factor/enable", requireAuth, h.mePasswordLimit(), h.enableTwoFactor)
	v1.POST("/me/two-factor/disable", requireAuth, h.mePasswordLimit(), h.disableTwoFactor)
	v1.POST("/me/two-factor/recovery-codes", requireAuth, h.mePasswordLimit(), h.regenerateRecoveryCodes)
}
