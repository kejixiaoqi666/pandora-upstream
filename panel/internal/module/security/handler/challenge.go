package handler

import (
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 异常来源先过人机验证（用户端与后台登录页共用，两个引擎都挂，本身不经防御判定）：
// GET /v1/guard/challenge 给前端要渲染的人机验证，POST /v1/guard/challenge 交令牌，通过后这个来源 IP 一段时间内不再被验证挡。

// 两个接口都不要登录，所以都按来源限流；键只用引擎认的来源地址（nginx 覆写的 X-Real-IP），请求里别的东西不进键。
//   - GET 每次读一遍注册设置（一条 SQL 加一次密钥解封）：按来源 IP 每分钟 challengeConfigPerMin 次；Redis 故障时放行，它只读配置。
//   - POST 每次要拿本站的 secret 去问人机验证服务商：按来源 IP 每分钟 challengeSolvePerMin 次，再按来源网段
//     （IPv4 /24、IPv6 /48）每 10 分钟 challengeSolveNetPer10Min 次——IPv6 换地址换不出新额度。严格模式，Redis 故障时拒绝。
//     正常用户 solvedTTL 内只需要过一次。
const (
	challengeConfigPerMin     = 30
	challengeSolvePerMin      = 10
	challengeSolveNetPer10Min = 60
)

func (h *Handler) limit(dims ...ratelimit.Dimension) gin.HandlerFunc {
	if h.lim == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return h.lim.Middleware(dims...)
}

func (h *Handler) challengeConfigLimit() gin.HandlerFunc {
	return h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("guard_challenge_cfg", challengeConfigPerMin), Key: ratelimit.ByIP})
}

func (h *Handler) challengeSolveLimit() gin.HandlerFunc {
	return h.limit(
		ratelimit.Dimension{Rule: ratelimit.PerMinute("guard_solve_ip", challengeSolvePerMin).StrictMode(), Key: ratelimit.ByIP},
		ratelimit.Dimension{Rule: ratelimit.PerWindow("guard_solve_net", challengeSolveNetPer10Min, 10*time.Minute).StrictMode(), Key: ratelimit.ByIPPrefix},
	)
}

type challengeConfigResponse struct {
	Captcha *challengeCaptcha `json:"captcha"`
}

type challengeCaptcha struct {
	Provider string `json:"provider"`
	SiteKey  string `json:"site_key"`
}

type solveRequest struct {
	Token string `json:"token" binding:"required,max=4096"`
}

func (h *Handler) challengeConfig(c *gin.Context) {
	provider, siteKey, ok, err := h.svc.ChallengeConfig(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := challengeConfigResponse{}
	if ok {
		out.Captcha = &challengeCaptcha{Provider: provider, SiteKey: siteKey}
	}
	httpx.OK(c, out)
}

func (h *Handler) solveChallenge(c *gin.Context) {
	var req solveRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	ctx := c.Request.Context()
	if err := h.svc.SolveChallenge(ctx, reqmeta.From(ctx).IP, req.Token); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}
