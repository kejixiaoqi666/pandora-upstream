package handler

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/notify/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// Alerts 是告警中心用到的 notify service 方法。
type Alerts interface {
	ListAlerts(ctx context.Context, openOnly bool, limit, offset int) (service.AlertPage, error)
	AckAlert(ctx context.Context, id uuid.UUID) (service.AlertView, error)
	AckAllAlerts(ctx context.Context) (int, error)
}

var _ Alerts = (*service.Service)(nil)

const (
	alertListDefault = 20
	alertListMax     = 100
)

// registerAlerts 挂告警中心的后台路由：读、确认一条、全部确认。确认只改「算不算待处理」，不挂幂等（重发结果一样）。
func registerAlerts(v1 *gin.RouterGroup, k route.Kit, svc Alerts) {
	h := alertsHandler{svc: svc}
	v1.GET("/alerts", k.RequireAuth, h.list)
	v1.POST("/alerts/ack-all", k.RequireAuth, h.ackAll)
	v1.POST("/alerts/:id/ack", k.RequireAuth, h.ack)
}

type alertsHandler struct{ svc Alerts }

type alertDTO struct {
	ID       uuid.UUID  `json:"id"`
	Source   string     `json:"source"`
	Severity string     `json:"severity"`
	Title    string     `json:"title"`
	Server   string     `json:"server"`
	Detail   string     `json:"detail"`
	Advice   string     `json:"advice"`
	Trace    string     `json:"trace"`
	Hits     int        `json:"hits"`
	FirstAt  time.Time  `json:"first_at"`
	LastAt   time.Time  `json:"last_at"`
	AckedAt  *time.Time `json:"acked_at"`
}

type alertsResponse struct {
	Alerts []alertDTO `json:"alerts"`
	Total  int64      `json:"total"`
	Open   int64      `json:"open"`
}

type ackAllResponse struct {
	Acked int `json:"acked"`
}

func toAlertDTO(a service.AlertView) alertDTO { return alertDTO(a) }

func (h alertsHandler) list(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, alertListDefault, alertListMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var openOnly bool
	switch c.Query("state") {
	case "", "open":
		openOnly = true
	case "all":
	default:
		httpx.Fail(c, errs.Invalid(map[string]string{"state": "只能是 open 或 all"}))
		return
	}
	page, err := h.svc.ListAlerts(c.Request.Context(), openOnly, limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := alertsResponse{Alerts: make([]alertDTO, 0, len(page.Items)), Total: page.Total, Open: page.Open}
	for _, a := range page.Items {
		out.Alerts = append(out.Alerts, toAlertDTO(a))
	}
	httpx.OK(c, out)
}

func (h alertsHandler) ack(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	a, err := h.svc.AckAlert(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toAlertDTO(a))
}

func (h alertsHandler) ackAll(c *gin.Context) {
	n, err := h.svc.AckAllAlerts(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, ackAllResponse{Acked: n})
}
