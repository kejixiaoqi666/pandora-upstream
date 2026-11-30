package handler

import (
	"context"
	"strings"

	"github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// planDetailResponse 组装写接口与详情共用的响应：只查这一个套餐的在用订阅数与可服务节点数。
func (h *Handler) planDetailResponse(ctx context.Context, d service.PlanDetail) (planDetailResponse, error) {
	subs, nodes, err := h.counts(ctx, []uuid.UUID{d.ID})
	if err != nil {
		return planDetailResponse{}, err
	}
	out := planDetailFrom(d)
	out.ActiveSubscriptions = subs[d.ID]
	out.NodeCount = nodes[d.ID]
	return out, nil
}

func (h *Handler) listPlans(c *gin.Context) {
	ctx := c.Request.Context()
	rows, err := h.svc.ListPlans(ctx, planFilterFrom(c))
	if err != nil {
		httpx.Fail(c, err)
		return
	}

	// 计数一次批量取：全部套餐 id 各查一遍。
	subs, nodes, err := h.counts(ctx, collectPlanIDs(rows))
	if err != nil {
		httpx.Fail(c, err)
		return
	}

	plans := make([]planRow, 0, len(rows))
	for _, r := range rows {
		plans = append(plans, planRowFrom(r, subs[r.ID], nodes[r.ID]))
	}

	httpx.OK(c, listPlansResponse{Plans: plans})
}

func (h *Handler) getPlan(c *gin.Context) {
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	d, err := h.svc.GetPlan(c.Request.Context(), planID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	plan, err := h.planDetailResponse(c.Request.Context(), d)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, getPlanResponse{Plan: plan})
}

func (h *Handler) createPlan(c *gin.Context) {
	var req createPlanRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	in, err := planCreateFrom(req)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	d, err := h.svc.CreatePlan(c.Request.Context(), in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	plan, err := h.planDetailResponse(c.Request.Context(), d)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, createPlanResponse{Plan: plan})
}

func (h *Handler) updateSales(c *gin.Context) {
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req salesUpdateRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	in, err := salesUpdateFrom(req)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	d, err := h.svc.UpdateSales(c.Request.Context(), planID, in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	plan, err := h.planDetailResponse(c.Request.Context(), d)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, getPlanResponse{Plan: plan})
}

func (h *Handler) reorderPlans(c *gin.Context) {
	var req reorderPlansRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	ids := make([]uuid.UUID, 0, len(req.IDs))
	for _, raw := range req.IDs {
		id, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"ids": "套餐 ID 格式不正确"}))
			return
		}
		ids = append(ids, id)
	}
	if err := h.svc.ReorderPlans(c.Request.Context(), ids); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, reorderPlansResponse{OK: true, Updated: len(ids)})
}

// planDeletedResponse 是删除套餐的回包：mode 是 purge（物理删除）或 soft（用过的，软删）。
type planDeletedResponse struct {
	Deleted bool   `json:"deleted"`
	Mode    string `json:"mode"`
}

// deletePlan 删除套餐：没用过的物理删除，用过的软删（老用户跑到到期、不能续费）；注册试用套餐回 409。
func (h *Handler) deletePlan(c *gin.Context) {
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	mode, err := h.svc.DeletePlan(c.Request.Context(), planID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, planDeletedResponse{Deleted: true, Mode: mode})
}

// planDeletePreviewResponse 是删套餐前的预检：会怎么删、还有几份在用的订阅（软删后它们跑到到期、不能续费）、
// 删不掉时的原因与该去哪改（fix：settings.signup = 注册设置里的试用套餐）。
type planDeletePreviewResponse struct {
	Mode                string `json:"mode"`
	ActiveSubscriptions int64  `json:"active_subscriptions"`
	Blocked             bool   `json:"blocked"`
	Reason              string `json:"reason"`
	Fix                 string `json:"fix"`
}

// planDeletePreview 对应 GET /v1/plans/:id/delete-preview：只读，不改任何数据。
func (h *Handler) planDeletePreview(c *gin.Context) {
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	ctx := c.Request.Context()
	p, err := h.svc.PreviewPlanDelete(ctx, planID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	subs, err := h.subs.LiveSubscriptionCounts(ctx, []uuid.UUID{planID})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, planDeletePreviewResponse{Mode: p.Mode, ActiveSubscriptions: subs[planID], Blocked: p.Blocked, Reason: p.Reason, Fix: p.Fix})
}

// savePlanResponse 是一次保存的回包：保存后的详情，与当场切到新版本的老用户订阅数（没勾同步为 0）。
type savePlanResponse struct {
	Plan                planDetailResponse `json:"plan"`
	SyncedSubscriptions int                `json:"synced_subscriptions"`
}

// savePlan 详情页一张表单一次保存（service.SavePlan）。
func (h *Handler) savePlan(c *gin.Context) {
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req savePlanRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	in, err := planSaveFrom(req)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.SavePlan(c.Request.Context(), planID, in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	plan, err := h.planDetailResponse(c.Request.Context(), res.Detail)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, savePlanResponse{Plan: plan, SyncedSubscriptions: res.Synced})
}
