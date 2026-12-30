// Package handler 是 auth 模块的 HTTP 层：登录、刷新、登出、会话管理、快捷登录，以及全站用的鉴权中间件。
package handler

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/aegispanel/aegis/internal/module/auth/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
)

// Auth 是 handler 用到的 auth service 方法；*service.Service 实现它。
type Auth interface {
	// LoginWithCaptcha 是 HTTP 口令登录的唯一入口（先过人机验证）；不经人机验证的 Login 不进这个接口
	LoginWithCaptcha(ctx context.Context, audience, email, password, captchaToken string) (service.Tokens, error)
	ConsumeQuickLogin(ctx context.Context, token string) (service.Tokens, error)
	// CompleteSecondFactor 是开了两步验证的账号登录的第二步
	CompleteSecondFactor(ctx context.Context, audience, challenge, code string) (service.Tokens, error)
	Refresh(ctx context.Context, audience, raw string) (service.Tokens, error)
	Logout(ctx context.Context, audience, rawRefresh string) error
	Authenticate(ctx context.Context, audience, bearer string) (authn.Principal, error)
	AdminProfile(ctx context.Context) (service.AdminProfile, error)
	ListSessions(ctx context.Context) ([]service.SessionInfo, error)
	RevokeSession(ctx context.Context, sid string) error
	RevokeOtherSessions(ctx context.Context) (int, error)
	IssueQuickLogin(ctx context.Context) (service.QuickLoginLink, error)
	StartMailLogin(ctx context.Context, email, captchaToken string) error
	ConsumeMailLogin(ctx context.Context, token string) (service.Tokens, error)
}

var _ Auth = (*service.Service)(nil)
var _ route.Module = (*Handler)(nil)

// Options 是 handler 的可调参数。
type Options struct {
	AuthPerMin   int  // config.RateLimit.AuthPerMin：认证入口每分钟次数
	SecureCookie bool // refresh cookie 带 Secure；装配方传 cfg.IsProduction()，handler 不另设缺省
}

// Handler 是 auth 模块的 HTTP 入口。
type Handler struct {
	svc     Auth
	tokens  APITokens          // AI 运维令牌的后台接口；没接上（单测）时不挂那三条路由
	preload Preload            // 用户端冷启动 refresh 顺带回的「我的套餐」（preload.go）；没接上时不带
	lim     *ratelimit.Limiter // nil 时不挂限流（单测用）
	opt     Options
	cop     *http.CrossOriginProtection
}

// New 构造 Handler。
func New(svc Auth, lim *ratelimit.Limiter, opt Options) *Handler {
	if opt.AuthPerMin < 1 {
		opt.AuthPerMin = 10
	}
	return &Handler{svc: svc, lim: lim, opt: opt, cop: http.NewCrossOriginProtection()}
}

// UseAPITokens 接上 AI 运维令牌的 service，后台才挂 /api-tokens。
func (h *Handler) UseAPITokens(t APITokens) { h.tokens = t }

// limit 挂限流；没有 Limiter 时放行。
func (h *Handler) limit(dims ...ratelimit.Dimension) gin.HandlerFunc {
	if h.lim == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return h.lim.Middleware(dims...)
}

// RegisterPublic 注册用户端路由。
func (h *Handler) RegisterPublic(v1 *gin.RouterGroup, k route.Kit) {
	n := h.opt.AuthPerMin
	authLimit := h.limit(
		ratelimit.Dimension{Rule: ratelimit.PerMinute("auth_route", n).StrictMode(), Key: ratelimit.ByRoute},
		ratelimit.Dimension{Rule: ratelimit.PerWindow("auth_net", n*6, 10*time.Minute).StrictMode(), Key: ratelimit.ByIPPrefix},
	)
	// 登录类接口会下发 HttpOnly 的 refresh cookie：挡跨站（防登录 CSRF）
	v1.POST("/auth/login", h.sameOrigin, authLimit, h.login(authn.AudiencePublic))
	v1.POST("/auth/login/second-factor", h.sameOrigin, authLimit, h.completeSecondFactor(authn.AudiencePublic))
	v1.POST("/auth/quick-login", k.Site(), h.sameOrigin, authLimit, h.consumeQuickLogin)
	v1.POST("/auth/refresh", h.sameOrigin,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("auth_refresh", n*6).StrictMode(), Key: ratelimit.ByIP}),
		h.refresh(authn.AudiencePublic))
	// 不挂 RequireAuth：access 过期时凭 cookie 也能登出
	v1.POST("/auth/logout", h.sameOrigin, h.logout(authn.AudiencePublic))
	v1.POST("/me/quick-login", k.RequireAuth, h.issueQuickLogin)
	v1.GET("/me/sessions", k.RequireAuth, h.listSessions)
	v1.DELETE("/me/sessions/:id", k.RequireAuth, h.revokeSession)
	v1.POST("/me/sessions/revoke-others", k.RequireAuth, h.revokeOtherSessions)
	v1.POST("/auth/mail-link/start", k.Site(), authLimit, h.startMailLink)
	v1.POST("/auth/mail-link/login", k.Site(), h.sameOrigin, authLimit, h.consumeMailLink)
}

// RegisterAdmin 注册管理端路由。/auth/login、/auth/refresh、/auth/logout 不能改名：后台只读模式按这几个模板放行。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	n := h.opt.AuthPerMin
	v1.POST("/auth/login", k.Site(), h.sameOrigin,
		// 与用户端一致：单 IP 每分钟 n 次，再加同网段 10 分钟总量，同网段内轮换 IP 也会撞到上限
		h.limit(
			ratelimit.Dimension{Rule: ratelimit.PerMinute("adm_auth", n).StrictMode(), Key: ratelimit.ByRoute},
			ratelimit.Dimension{Rule: ratelimit.PerWindow("adm_auth_net", n*6, 10*time.Minute).StrictMode(), Key: ratelimit.ByIPPrefix},
		),
		h.login(authn.AudienceAdmin))
	v1.POST("/auth/login/second-factor", k.Site(), h.sameOrigin,
		h.limit(
			ratelimit.Dimension{Rule: ratelimit.PerMinute("adm_auth", n).StrictMode(), Key: ratelimit.ByRoute},
			ratelimit.Dimension{Rule: ratelimit.PerWindow("adm_auth_net", n*6, 10*time.Minute).StrictMode(), Key: ratelimit.ByIPPrefix},
		),
		h.completeSecondFactor(authn.AudienceAdmin))
	v1.POST("/auth/refresh", h.sameOrigin,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("adm_refresh", n*6).StrictMode(), Key: ratelimit.ByIP}),
		h.refresh(authn.AudienceAdmin))
	v1.POST("/auth/logout", h.sameOrigin, h.logout(authn.AudienceAdmin))
	v1.GET("/me", k.RequireAuth, h.adminMe)
	if h.tokens != nil {
		gate := k.Switch(settingssvc.SwitchReleaseAdminMCP)
		v1.GET("/api-tokens", k.RequireAuth, gate, h.listAPITokens)
		v1.POST("/api-tokens", k.RequireAuth, gate, h.createAPIToken)
		v1.DELETE("/api-tokens/:id", k.RequireAuth, gate, h.revokeAPIToken)
	}
}

func (h *Handler) login(aud string) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req loginRequest
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
		if strings.Contains(req.Email, "\x00") {
			httpx.Fail(c, errs.Invalid(map[string]string{"email": "格式不正确"}))
			return
		}
		if strings.Contains(req.Password, "\x00") {
			httpx.Fail(c, errs.Invalid(map[string]string{"password": "格式不正确"})) //nolint:gosec // G101：键是字段名 password，值是报错文案，不是凭据
			return
		}
		t, err := h.svc.LoginWithCaptcha(c.Request.Context(), aud, req.Email, req.Password, req.CaptchaToken)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		if t.SecondFactor != "" {
			httpx.OK(c, secondFactorOut(t))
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

func (h *Handler) consumeQuickLogin(c *gin.Context) {
	var req quickLoginRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	t, err := h.svc.ConsumeQuickLogin(c.Request.Context(), req.Token)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	h.setRefreshCookie(c, authn.AudiencePublic, t.Refresh, t.RefreshExpires)
	httpx.OK(c, tokenOut(t))
}

func (h *Handler) refresh(aud string) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, err := c.Cookie(cookieName(aud))
		if err != nil || raw == "" {
			httpx.Fail(c, errs.New(errs.Unauthorized))
			return
		}
		t, err := h.svc.Refresh(c.Request.Context(), aud, raw)
		if err != nil {
			if errs.As(err).Code == errs.Unauthorized {
				h.clearRefreshCookie(c, aud)
			}
			httpx.Fail(c, err)
			return
		}
		h.setRefreshCookie(c, aud, t.Refresh, t.RefreshExpires)
		httpx.OK(c, refreshResponse{tokenResponse: tokenOut(t), MeSubscriptions: h.preloadFor(c, aud, t.AccessToken)})
	}
}

func (h *Handler) logout(aud string) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, _ := c.Cookie(cookieName(aud))
		if err := h.svc.Logout(c.Request.Context(), aud, raw); err != nil {
			httpx.Fail(c, err)
			return
		}
		h.clearRefreshCookie(c, aud)
		httpx.NoContent(c)
	}
}

func (h *Handler) issueQuickLogin(c *gin.Context) {
	l, err := h.svc.IssueQuickLogin(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, quickLoginResponse{
		Token:     l.Token,
		ExpiresAt: l.ExpiresAt.UTC().Format(time.RFC3339),
		ExpiresIn: l.ExpiresIn,
	})
}

func (h *Handler) listSessions(c *gin.Context) {
	list, err := h.svc.ListSessions(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]sessionDTO, 0, len(list))
	for _, s := range list {
		out = append(out, sessionDTO{
			ID:         s.ID,
			Current:    s.Current,
			UserAgent:  s.UserAgent,
			CreatedAt:  s.CreatedAt.UTC().Format(time.RFC3339),
			LastSeenAt: s.LastSeenAt.UTC().Format(time.RFC3339),
			ExpiresAt:  s.ExpiresAt.UTC().Format(time.RFC3339),
		})
	}
	httpx.OK(c, sessionsResponse{Sessions: out})
}

func (h *Handler) revokeSession(c *gin.Context) {
	if err := h.svc.RevokeSession(c.Request.Context(), c.Param("id")); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, revokeSessionResponse{Revoked: true})
}

// revokeOtherSessions 是用户端「登出其他设备」：保留当前会话，回吊销了几条。
func (h *Handler) revokeOtherSessions(c *gin.Context) {
	n, err := h.svc.RevokeOtherSessions(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, revokeOthersResponse{Revoked: n})
}

func (h *Handler) adminMe(c *gin.Context) {
	p, err := h.svc.AdminProfile(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, adminMeResponse{
		UserID:      p.UserID.String(),
		Email:       p.Email,
		DisplayName: p.DisplayName,
	})
}

func tokenOut(t service.Tokens) tokenResponse {
	return tokenResponse{AccessToken: t.AccessToken, TokenType: "Bearer", ExpiresIn: t.ExpiresIn}
}
