package handler

import (
	"net/http"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

const (
	publicRefreshCookie = "pandora_rt"
	adminRefreshCookie  = "pandora_admin_rt"
	// refresh cookie 只随 /v1/auth/* 发出（refresh、logout）
	refreshCookiePath = "/v1/auth"
)

// cookieName 返回该域的 refresh cookie 名。
func cookieName(aud string) string {
	if aud == authn.AudienceAdmin {
		return adminRefreshCookie
	}
	return publicRefreshCookie
}

// setRefreshCookie 写入 refresh cookie；value 为空表示不改。
func (h *Handler) setRefreshCookie(c *gin.Context, aud, value string, expires time.Time) {
	if value == "" {
		return
	}
	maxAge := int(time.Until(expires).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(c.Writer, &http.Cookie{ //nolint:gosec // G124：Secure 由配置键 env（PANDORA_ENV）决定，缺省 production 即带 Secure；只有 development 走 http 时不带
		Name:     cookieName(aud),
		Value:    value,
		Path:     refreshCookiePath,
		Expires:  expires,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   h.opt.SecureCookie,
		SameSite: http.SameSiteStrictMode,
	})
}

// clearRefreshCookie 让浏览器删掉 refresh cookie。
func (h *Handler) clearRefreshCookie(c *gin.Context, aud string) {
	http.SetCookie(c.Writer, &http.Cookie{ //nolint:gosec // G124：Secure 由配置键 env（PANDORA_ENV）决定，缺省 production 即带 Secure；只有 development 走 http 时不带
		Name:     cookieName(aud),
		Value:    "",
		Path:     refreshCookiePath,
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   h.opt.SecureCookie,
		SameSite: http.SameSiteStrictMode,
	})
}

// sameOrigin 挡跨站请求（凭 cookie 的 refresh、logout）：用标准库 CrossOriginProtection 看 Sec-Fetch-Site / Origin。
func (h *Handler) sameOrigin(c *gin.Context) {
	if err := h.cop.Check(c.Request); err != nil {
		// 浏览器端只看到「没有权限执行此操作」，查原因靠这条：Origin 与 Host 对不上，或 Sec-Fetch-Site 是 same-site / cross-site
		plog.From(c.Request.Context()).Warn("跨站检查拒绝了请求",
			zap.String("path", c.FullPath()),
			zap.String("origin", c.GetHeader("Origin")),
			zap.String("host", c.Request.Host),
			zap.String("sec_fetch_site", c.GetHeader("Sec-Fetch-Site")),
			zap.String("sec_fetch_mode", c.GetHeader("Sec-Fetch-Mode")),
			zap.String("user_agent", c.Request.UserAgent()))
		httpx.Fail(c, errs.New(errs.Forbidden))
		return
	}
	c.Next()
}
