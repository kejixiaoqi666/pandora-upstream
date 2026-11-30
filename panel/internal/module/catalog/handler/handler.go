// Package handler 是 catalog 模块的 HTTP 层：后台的套餐（详情一张表单一次保存）与独立节点商品、用户端的公开目录。
//
// 金额在 JSON 里一律是整数分（money.FromCents / money.MustCents 换算），流量一律字节。
// 后台列表与详情里的「在用订阅数」「可服务节点数」属于别的模块，经可选端口取；没装配时计数为 0。
package handler

import (
	"context"

	"github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Service 是 handler 用到的 catalog service 方法；*service.Service 实现它。
type Service interface {
	ListPlans(ctx context.Context, filter service.PlanFilter) ([]service.PlanSummary, error)
	GetPlan(ctx context.Context, planID uuid.UUID) (service.PlanDetail, error)
	CreatePlan(ctx context.Context, in service.PlanCreate) (service.PlanDetail, error)
	DeletePlan(ctx context.Context, planID uuid.UUID) (string, error)
	PreviewPlanDelete(ctx context.Context, planID uuid.UUID) (service.PlanDeletePreview, error)
	UpdateSales(ctx context.Context, planID uuid.UUID, in service.SalesUpdate) (service.PlanDetail, error)
	SavePlan(ctx context.Context, planID uuid.UUID, in service.PlanSave) (service.SaveResult, error)
	ReorderPlans(ctx context.Context, ids []uuid.UUID) error
	CustomerCatalog(ctx context.Context, userID *uuid.UUID) ([]service.OfferPlan, error)
	ListNodeProducts(ctx context.Context) ([]service.NodeProduct, error)
	CreateNodeProduct(ctx context.Context, in service.NodeProductInput) (service.NodeProduct, error)
	UpdateNodeProduct(ctx context.Context, id uuid.UUID, in service.NodeProductPatch) (service.NodeProduct, error)
	ArchiveNodeProduct(ctx context.Context, id uuid.UUID, rowVersion int64) (service.NodeProduct, error)
}

// SubscriptionCounter 由 subscription 模块实现：每个套餐在用（未到期）的订阅数，一条 SQL。
type SubscriptionCounter interface {
	LiveSubscriptionCounts(ctx context.Context, planIDs []uuid.UUID) (map[uuid.UUID]int64, error)
}

// NodeCounter 由 node 模块实现：每个套餐绑定线路里可服务的节点数，一条 SQL。
type NodeCounter interface {
	ServingNodeCounts(ctx context.Context, planIDs []uuid.UUID) (map[uuid.UUID]int64, error)
}

var _ Service = (*service.Service)(nil)
var _ route.Module = (*Handler)(nil)

// Handler 是 catalog 模块的 HTTP 入口。
type Handler struct {
	svc   Service
	subs  SubscriptionCounter
	nodes NodeCounter
}

// New 构造 Handler。
func New(svc Service) *Handler { return &Handler{svc: svc} }

// UseSubscriptionCounter 只在启动装配时调用。
func (h *Handler) UseSubscriptionCounter(c SubscriptionCounter) { h.subs = c }

// UseNodeCounter 只在启动装配时调用。
func (h *Handler) UseNodeCounter(c NodeCounter) { h.nodes = c }

// RegisterPublic 注册用户端路由：公开目录不要求登录（带了登录态就按用户组过滤可见性）。
func (h *Handler) RegisterPublic(v1 *gin.RouterGroup, _ route.Kit) {
	v1.GET("/plans", h.customerPlans)
}

// RegisterAdmin 注册后台路由。套餐详情整张表单 PUT /plans/:id 一次保存（列表行内的销售开关仍走 /sales），
// 都带 expected_row_version 做乐观锁。
// `GET /plans/:id/pools`（绑池选择器）由 node 模块注册。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/plans", k.RequireAuth, h.listPlans)
	v1.GET("/plans/:id", k.RequireAuth, h.getPlan)
	v1.POST("/plans", k.RequireAuth, k.Idempotency("catalog_plan_create"), h.createPlan)
	v1.PUT("/plans/order", k.RequireAuth, k.Idempotency("catalog_plan_order"), h.reorderPlans)
	v1.PUT("/plans/:id", k.RequireAuth, k.Idempotency("catalog_plan_save"), h.savePlan)
	v1.DELETE("/plans/:id", k.RequireAuth, k.Idempotency("catalog_plan_delete"), h.deletePlan)
	v1.GET("/plans/:id/delete-preview", k.RequireAuth, h.planDeletePreview)
	v1.PUT("/plans/:id/sales", k.RequireAuth, k.Idempotency("catalog_plan_sales"), h.updateSales)
	h.registerNodeProducts(v1, k)
}

// counts 一次批量取列表或单个套餐的在用订阅数与可服务节点数；端口没装配时计数为 0。
func (h *Handler) counts(ctx context.Context, planIDs []uuid.UUID) (subs, nodes map[uuid.UUID]int64, err error) {
	subs = map[uuid.UUID]int64{}
	nodes = map[uuid.UUID]int64{}
	if len(planIDs) == 0 {
		return subs, nodes, nil
	}
	if h.subs != nil {
		m, err := h.subs.LiveSubscriptionCounts(ctx, planIDs)
		if err != nil {
			return nil, nil, err
		}
		if m != nil {
			subs = m
		}
	}
	if h.nodes != nil {
		m, err := h.nodes.ServingNodeCounts(ctx, planIDs)
		if err != nil {
			return nil, nil, err
		}
		if m != nil {
			nodes = m
		}
	}
	return subs, nodes, nil
}
