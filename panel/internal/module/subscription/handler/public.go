package handler

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// subID 解析路径里的订阅 id；格式不对按不存在处理。
func subID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return uuid.Nil, false
	}
	return id, true
}

// mySubscriptions 是用户端「我的套餐」。
func (h *Handler) mySubscriptions(c *gin.Context) {
	out, err := h.MySubscriptions(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, out)
}

// MySubscriptions 是 GET /me/subscriptions 的正文，主体取自 ctx。
// 用户端冷启动的 refresh 也经它把同一份正文顺带回去（auth handler 的 UsePreload）。
func (h *Handler) MySubscriptions(ctx context.Context) (any, error) {
	res, err := h.svc.MySubscriptions(ctx)
	if err != nil {
		return nil, err
	}
	return mySubscriptionsFrom(res)
}

// renameSubscription 给本人的一份订阅起名、改名或清除名字。
func (h *Handler) renameSubscription(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	var req renameRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.SetMyLabel(c.Request.Context(), id, req.Label)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, renameResponse{Label: res.Label, ClientName: res.ClientName})
}

// orderSubscriptions 保存用户给自己几份排的顺序。
func (h *Handler) orderSubscriptions(c *gin.Context) {
	var req orderRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.SetMyOrder(c.Request.Context(), req.IDs); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

// linkCopied 记本人复制了一份订阅链接（审计）。
func (h *Handler) linkCopied(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	if err := h.svc.NoteLinkCopied(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}
