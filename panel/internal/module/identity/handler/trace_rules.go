package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// traceRuleRequest 是溯源页「加入名单」的请求体：token 是行上「显示」令牌。
type traceRuleRequest struct {
	Token          string `json:"token"`
	Action         string `json:"action"`
	Scope          string `json:"scope"`
	Note           string `json:"note"`
	Reason         string `json:"reason"`
	ExpiresMinutes int    `json:"expires_minutes"`
}

// traceRuleResponse 里 existing 为真表示名单里本来就有这一条，没有新增。
type traceRuleResponse struct {
	Existing bool `json:"existing"`
}

func (h *Handler) traceAddRule(c *gin.Context) {
	var req traceRuleRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := h.svc.TraceAddRule(c.Request.Context(), service.TraceRuleRequest{
		Token: req.Token, Action: req.Action, Scope: req.Scope, Note: req.Note, Reason: req.Reason, ExpiresMinutes: req.ExpiresMinutes,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, traceRuleResponse{Existing: r.Existing})
}
