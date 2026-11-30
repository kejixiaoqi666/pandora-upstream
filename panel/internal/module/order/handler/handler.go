// Package handler 是 order 模块的 HTTP 层：用户端报价、下单（含换套餐、叠加）、支付、取消、查单与我的订单；
// 后台订单列表、详情、取消、标记已支付、查单与人工开单。
package handler

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/order/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// Service 是 handler 用到的 order service 方法；*service.Service 实现它。
type Service interface {
	Quote(ctx context.Context, in service.QuoteInput) (service.QuoteResult, error)
	CreateNewOrder(ctx context.Context, in service.NewOrderInput) (service.Created, error)
	CreateRenewalOrder(ctx context.Context, in service.RenewalOrderInput) (service.Created, error)
	CreateStackOrder(ctx context.Context, in service.StackOrderInput) (service.Created, error)
	CreateNodeOrder(ctx context.Context, in service.NodeOrderInput) (service.Created, error)
	NodeShop(ctx context.Context) ([]service.NodeShopItem, error)
	CreateResetOrder(ctx context.Context, in service.ResetOrderInput) (service.Created, error)
	CreateBoostOrder(ctx context.Context, in service.BoostOrderInput) (service.Created, error)
	Landings(ctx context.Context, planID uuid.UUID) (service.Landings, error)
	CreatePlanChangeOrder(ctx context.Context, in service.PlanChangeOrderInput) (service.Created, error)
	ManualPreview(ctx context.Context, in service.ManualPreviewInput) (service.ManualPreview, error)
	CreateManualOrder(ctx context.Context, in service.ManualOrderInput) (service.Created, error)
	CreateTopup(ctx context.Context, in service.TopupInput) (service.TopupCreated, error)
	Pay(ctx context.Context, in service.PayInput) (paymentsvc.IntentResult, error)
	Query(ctx context.Context, orderID uuid.UUID) (service.QueryResult, error)
	AdminQuery(ctx context.Context, orderID uuid.UUID) (service.QueryResult, error)
	MarkPaid(ctx context.Context, in service.MarkPaidInput) (service.MarkPaidResult, error)
	Cancel(ctx context.Context, in service.CancelInput) (service.CancelResult, error)
	MyOrders(ctx context.Context, f service.ListFilter) (service.MyOrderList, error)
	MyLegacyOrders(ctx context.Context, f service.LegacyFilter) (service.LegacyOrderList, error)
	AdminLegacyOrders(ctx context.Context, f service.LegacyFilter) (service.LegacyOrderList, error)
	MyOrder(ctx context.Context, id uuid.UUID) (service.MyOrderDetail, error)
	AdminOrders(ctx context.Context, f service.ListFilter) (service.AdminOrderList, error)
	AdminOrder(ctx context.Context, id uuid.UUID) (service.AdminOrderDetail, error)
	AdminOrderPayments(ctx context.Context, id uuid.UUID) (paymentsvc.OrderHistory, error)
}

var _ Service = (*service.Service)(nil)
var _ route.Module = (*Handler)(nil)

// 幂等作用域（新购与后台人工单共用 order_create）。
const (
	ScopeOrderCreate      = "order_create"
	ScopeRenewalCreate    = "subscription_renewal_create"
	ScopeStackCreate      = "subscription_stack_create"
	ScopeNodeOrderCreate  = "node_order_create"
	ScopePlanChangeCreate = "subscription_change_plan_create"
	ScopeTopupCreate      = "balance_topup_create"
	ScopeAdminCancel      = "admin_order_cancel"
	ScopeAdminMarkPaid    = "admin_order_mark_paid"
	ScopeAdminQuery       = "admin_order_query"
)

// SwitchCheckout 是下单与支付的功能开关；取消、查单、我的订单不受它管。
const SwitchCheckout = "billing.checkout"

// PayPerMinute 是用户端发起支付每个账号每分钟的上限（加密货币渠道每次都要去渠道建发票）。
const PayPerMinute = 10

// QueryPerMinute 是用户端查单每个账号每分钟的上限（每查一次都要打渠道接口）。
const QueryPerMinute = 6

// 列表分页口径。
const (
	customerListDefault = 20
	adminListDefault    = 25
	listMax             = 100
)

// Handler 是 order 模块的 HTTP 入口。
type Handler struct {
	svc Service
	lim *ratelimit.Limiter
}

// New 构造 Handler；lim 为 nil 时查单不限流（只用于测试）。
func New(svc Service, lim *ratelimit.Limiter) *Handler { return &Handler{svc: svc, lim: lim} }

// RegisterPublic 注册用户端路由。
func (h *Handler) RegisterPublic(v1 *gin.RouterGroup, k route.Kit) {
	checkout := k.Switch(SwitchCheckout)
	v1.POST("/orders", k.RequireAuth, checkout, k.Idempotency(ScopeOrderCreate), h.createOrder)
	v1.POST("/me/subscriptions/:id/renew", k.RequireAuth, checkout, k.Idempotency(ScopeRenewalCreate), h.createRenewal)
	// 换套餐有自己的幂等域；金额走统一报价的 action=change
	v1.POST("/me/subscriptions/:id/change-plan", k.RequireAuth, checkout, k.Idempotency(ScopePlanChangeCreate), h.createPlanChange)
	// 一次性套餐叠加：金额走统一报价的 action=stack
	v1.POST("/me/subscriptions/:id/stack", k.RequireAuth, checkout, k.Idempotency(ScopeStackCreate), h.createStack)
	// 买（或续）一个独立节点：金额走统一报价的 action=node。卖不卖另看发布开关 release.billing.node_shop
	// （service 里判：报价的 action 在请求体里，路由中间件管不到），关着时建单与报价 503、商品列表为空
	v1.POST("/me/node-orders", k.RequireAuth, checkout, k.Idempotency(ScopeNodeOrderCreate), h.createNodeOrder)
	// 独立节点商品列表：只是看，不挂下单开关（迁移前就是这样）
	v1.GET("/me/node-shop", k.RequireAuth, h.nodeShop)
	// 买流量重置（xb-order #32）：重置哪一份由路径给出，金额走统一报价的 action=reset
	v1.POST("/me/subscriptions/:id/traffic-reset", k.RequireAuth, checkout, k.Idempotency(ScopeOrderCreate), h.createResetOrder)
	// 买流量加油包：加油包加到哪一份由路径给出，买哪一档（字节数）在请求体，金额走统一报价的 action=boost。
	// 卖不卖另看发布开关 release.billing.traffic_boost（service 里判），关着时建单 503、报价为空
	v1.POST("/me/subscriptions/:id/boost", k.RequireAuth, checkout, k.Idempotency(ScopeOrderCreate), h.createBoostOrder)
	v1.POST("/me/topups", k.RequireAuth, checkout, k.Idempotency(ScopeTopupCreate), h.createTopup)
	v1.POST("/me/checkout/quote", k.RequireAuth, checkout, h.quote)
	// 买某个套餐可以落到哪里，用户自己选
	v1.GET("/me/checkout/landings", k.RequireAuth, checkout, h.landings)
	// 发起支付不加幂等键：在途意图由 payment 复用，连点两次拿回同一个收银台；按账号每分钟 10 次
	v1.POST("/orders/:id/pay", k.RequireAuth, checkout, h.pay)
	v1.POST("/orders/:id/cancel", k.RequireAuth, h.cancel)
	// 查单不挂 checkout 开关（开关只停新支付）；按账号每分钟 6 次
	v1.POST("/orders/:id/query", k.RequireAuth, h.query)
	v1.GET("/orders", k.RequireAuth, h.myOrders)
	// 迁入的旧系统历史订单，只读；路径不放在 /orders 下，免得与 /orders/:id 抢路由
	v1.GET("/legacy-orders", k.RequireAuth, h.myLegacyOrders)
	v1.GET("/orders/:id", k.RequireAuth, h.myOrder)
}

// RegisterAdmin 注册后台路由。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/orders", k.RequireAuth, h.adminOrders)
	v1.GET("/legacy-orders", k.RequireAuth, h.adminLegacyOrders)
	// 人工单动真金白银或真权益（线下已收款直接记收入）：与标记已支付同门槛，挂幂等键；
	// 作用域与新购同为 order_create（人工单本来就是一次建单）。预览只读，不挂幂等键
	v1.POST("/orders/manual", k.RequireAuth, k.Idempotency(ScopeOrderCreate), h.createManualOrder)
	v1.POST("/orders/manual/preview", k.RequireAuth, h.previewManualOrder)
	v1.GET("/orders/:id", k.RequireAuth, h.adminOrder)
	v1.GET("/orders/:id/payments", k.RequireAuth, h.adminOrderPayments)
	v1.POST("/orders/:id/cancel", k.RequireAuth, k.Idempotency(ScopeAdminCancel), h.adminCancel)
	v1.POST("/orders/:id/mark-paid", k.RequireAuth, k.Idempotency(ScopeAdminMarkPaid), h.markPaid)
	v1.POST("/orders/:id/query", k.RequireAuth, k.Idempotency(ScopeAdminQuery), h.adminQuery)
}

// pathID 解析路径里的 id；格式不对按不存在处理（不告诉试探者哪种格式是对的）。
func pathID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return uuid.Nil, false
	}
	return id, true
}
