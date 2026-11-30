package handler

import (
	"context"
	"io"

	"github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Service 是 handler 用到的 audit service 方法（便于测试替换）。
type Service interface {
	List(ctx context.Context, f service.Filter, p service.Page) ([]service.Row, int64, error)
	ExportCSV(ctx context.Context, f service.Filter, open func() io.Writer) error
	Timeline(ctx context.Context, userID uuid.UUID, category string, p service.Page) ([]service.Row, int64, error)
}

// Handler 注册后台审计 HTTP 路由。
type Handler struct{ svc Service }

// New 构造审计 handler。
func New(svc Service) *Handler { return &Handler{svc: svc} }

// RegisterPublic 用户端无审计接口。
func (h *Handler) RegisterPublic(_ *gin.RouterGroup, _ route.Kit) {}

// RegisterAdmin 挂后台 /v1/audit 路由。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/audit", k.RequireAuth, h.list)
	v1.GET("/audit/export", k.RequireAuth, h.export)
	v1.GET("/users/:id/timeline", k.RequireAuth, h.timeline)
}

func (h *Handler) list(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, 50, 200)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var req listAuditRequest
	if err := httpx.BindQuery(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, err := h.svc.List(c.Request.Context(), req.filter(), service.Page{Limit: limit, Offset: offset})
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

func (h *Handler) export(c *gin.Context) {
	var req exportAuditRequest
	if err := httpx.BindQuery(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	from, to, err := parseExportRange(req.From, req.To)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	f := req.exportFilter(from, to)

	started := false
	open := func() io.Writer {
		started = true
		return startCSV(c)
	}

	if err := h.svc.ExportCSV(c.Request.Context(), f, open); err != nil {
		if !started {
			httpx.Fail(c, err)
			return
		}
		plog.From(c.Request.Context()).Error("audit export aborted", zap.Error(err))
		c.Abort()
		return
	}
}

var _ route.Module = (*Handler)(nil)
