package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// 异常来源先过人机验证（门户与后台登录页共用，两个引擎都挂，本身不经防御判定）：
// GET /v1/guard/challenge 给前端要渲染的人机验证，POST /v1/guard/challenge 交令牌，通过后这个来源 IP 一段时间内不再被验证挡。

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
