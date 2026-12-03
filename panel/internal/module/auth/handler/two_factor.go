package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/auth/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// secondFactorRequest 是两步验证登录第二步：第一步给的凭证加动态码（或恢复码）。
type secondFactorRequest struct {
	Challenge string `json:"challenge" binding:"required,max=128"`
	Code      string `json:"code" binding:"required,max=32"`
}

// secondFactorResponse 是第一步通过、还差动态码时的响应（没有令牌、不下发 cookie）。
type secondFactorResponse struct {
	TwoFactorRequired bool   `json:"two_factor_required"`
	Challenge         string `json:"challenge"`
	ExpiresIn         int    `json:"expires_in"`
}

func secondFactorOut(t service.Tokens) secondFactorResponse {
	return secondFactorResponse{TwoFactorRequired: true, Challenge: t.SecondFactor, ExpiresIn: t.SecondFactorExpiresIn}
}

func (h *Handler) completeSecondFactor(aud string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req secondFactorRequest
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
		t, err := h.svc.CompleteSecondFactor(c.Request.Context(), aud, req.Challenge, req.Code)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		h.setRefreshCookie(c, aud, t.Refresh, t.RefreshExpires)
		httpx.OK(c, loginResponse{
			AccessToken: t.AccessToken,
			TokenType:   "Bearer",
			ExpiresIn:   t.ExpiresIn,
			UserID:      t.UserID.String(),
		})
	}
}
