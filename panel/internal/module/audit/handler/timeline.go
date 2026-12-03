package handler

import (
	"github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// timelineRequest 是用户时间线的查询参数。
type timelineRequest struct {
	Category string `form:"category" binding:"max=20"`
}

// timeline 是 GET /v1/users/:id/timeline：某个用户本人做的操作，加上别人对这个账号做的操作。
func (h *Handler) timeline(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"id": "用户 ID 格式不正确"}))
		return
	}
	limit, offset, err := pagination.Parse(c, 50, 200)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req timelineRequest
	if err := httpx.BindQuery(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, err := h.svc.Timeline(c.Request.Context(), id, req.Category, service.Page{Limit: limit, Offset: offset})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	events := make([]auditEventResponse, len(rows))
	for i, r := range rows {
		events[i] = toAuditEvent(r)
	}
	httpx.OK(c, listAuditResponse{Events: events, Total: total})
}
