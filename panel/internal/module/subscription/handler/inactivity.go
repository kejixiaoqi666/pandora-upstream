package handler

// 订阅不活跃暂停的 HTTP 面（用户 2026-12-08 定）：后台策略、预览、已暂停列表、手动暂停 / 恢复、豁免；用户端自助恢复。

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// InactivityService 是暂停相关的 service 方法。
type InactivityService interface {
	InactivityPreview(ctx context.Context, p *service.InactivityPolicy) (service.InactivityView, error)
	SetInactivityPolicy(ctx context.Context, p service.InactivityPolicy) (bool, error)
	AdminPausedList(ctx context.Context, by string, limit, offset int) (service.PausedPage, error)
	AdminPause(ctx context.Context, id uuid.UUID) error
	AdminResume(ctx context.Context, ids []uuid.UUID) (int, error)
	SetInactivityExempt(ctx context.Context, id uuid.UUID, exempt bool) error
	MyResume(ctx context.Context, id uuid.UUID) error
}

// pausedPageMax 是后台已暂停列表一页最多几份。
const pausedPageMax = 200

// registerAdminInactivity 注册后台路由。重放结果相同（暂停已暂停的回 409、恢复已恢复的计 0），不挂幂等。
func (h *Handler) registerAdminInactivity(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/subscription-inactivity", k.RequireAuth, h.adminInactivity)
	v1.PUT("/subscription-inactivity", k.RequireAuth, h.adminSaveInactivity)
	v1.POST("/subscription-inactivity/preview", k.RequireAuth, h.adminPreviewInactivity)
	v1.GET("/subscription-inactivity/paused", k.RequireAuth, h.adminPausedList)
	v1.POST("/subscription-inactivity/resume", k.RequireAuth, h.adminResume)
	v1.POST("/subscriptions/:id/pause", k.RequireAuth, h.adminPause)
	v1.PUT("/subscriptions/:id/inactivity-exempt", k.RequireAuth, h.adminSetExempt)
}

type inactivityPolicyDTO struct {
	Enabled     bool `json:"enabled"`
	Days        int  `json:"days"`
	ThresholdMB int  `json:"threshold_mb"`
}

type inactivityResponse struct {
	Enabled     bool `json:"enabled"`
	Days        int  `json:"days"`
	ThresholdMB int  `json:"threshold_mb"`
	// WouldPause 是按这份策略现在满窗口且用量不足的订阅数（不含管理员、豁免、已暂停）；开启后它们先收预告，3 天后才暂停
	WouldPause int `json:"would_pause"`
}

func inactivityFrom(v service.InactivityView) inactivityResponse {
	return inactivityResponse{Enabled: v.Policy.Enabled, Days: v.Policy.Days, ThresholdMB: v.Policy.ThresholdMB, WouldPause: v.WouldPause}
}

func (d inactivityPolicyDTO) policy() service.InactivityPolicy {
	return service.InactivityPolicy{Enabled: d.Enabled, Days: d.Days, ThresholdMB: d.ThresholdMB}
}

func (h *Handler) adminInactivity(c *gin.Context) {
	v, err := h.svc.InactivityPreview(c.Request.Context(), nil)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, inactivityFrom(v))
}

func (h *Handler) adminSaveInactivity(c *gin.Context) {
	var req inactivityPolicyDTO
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if _, err := h.svc.SetInactivityPolicy(c.Request.Context(), req.policy()); err != nil {
		httpx.Fail(c, err)
		return
	}
	h.adminInactivity(c)
}

func (h *Handler) adminPreviewInactivity(c *gin.Context) {
	var req inactivityPolicyDTO
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	p := req.policy()
	v, err := h.svc.InactivityPreview(c.Request.Context(), &p)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, inactivityFrom(v))
}

type pausedItemDTO struct {
	ID        string     `json:"id"`
	UserID    string     `json:"user_id"`
	UserEmail string     `json:"user_email"`
	PlanID    string     `json:"plan_id"`
	PlanName  string     `json:"plan_name"`
	Label     *string    `json:"label"`
	Reseller  bool       `json:"reseller"`
	PausedAt  time.Time  `json:"paused_at"`
	PausedBy  string     `json:"paused_by"`
	PeriodEnd *time.Time `json:"current_period_end"` // 永久的为 null
}

type pausedListResponse struct {
	Items []pausedItemDTO `json:"items"`
	Total int             `json:"total"`
}

func (h *Handler) adminPausedList(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, 50, pausedPageMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	page, err := h.svc.AdminPausedList(c.Request.Context(), c.Query("by"), limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := pausedListResponse{Items: make([]pausedItemDTO, 0, len(page.Items)), Total: page.Total}
	for _, it := range page.Items {
		d := pausedItemDTO{
			ID: it.ID.String(), UserID: it.UserID.String(), UserEmail: it.Email, PlanID: it.PlanID.String(), PlanName: it.PlanName,
			Label: it.Label, Reseller: it.Reseller, PausedAt: it.PausedAt.UTC(), PausedBy: it.PausedBy,
		}
		if !it.Permanent {
			end := it.PeriodEnd.UTC()
			d.PeriodEnd = &end
		}
		out.Items = append(out.Items, d)
	}
	httpx.OK(c, out)
}

type resumeRequest struct {
	IDs []uuid.UUID `json:"ids" binding:"required,min=1,max=500"`
}

type resumeResponse struct {
	Resumed int `json:"resumed"`
}

func (h *Handler) adminResume(c *gin.Context) {
	var req resumeRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	n, err := h.svc.AdminResume(c.Request.Context(), req.IDs)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, resumeResponse{Resumed: n})
}

func (h *Handler) adminPause(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	if err := h.svc.AdminPause(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type exemptRequest struct {
	Exempt *bool `json:"exempt" binding:"required"`
}

func (h *Handler) adminSetExempt(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	var req exemptRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.SetInactivityExempt(c.Request.Context(), id, *req.Exempt); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

func (h *Handler) myResume(c *gin.Context) {
	id, ok := subID(c)
	if !ok {
		return
	}
	if err := h.svc.MyResume(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}
