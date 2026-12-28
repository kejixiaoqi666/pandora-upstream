// Package handler 是 payment 模块的 HTTP 层：用户端支付方式与渠道回调、后台渠道与挂账。
package handler

import (
	"context"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
	"github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Service 是 handler 用到的 payment service 方法；*service.Service 实现它。
type Service interface {
	PaymentMethods(ctx context.Context, amount *decimal.Decimal) ([]service.PaymentMethod, error)
	PaymentSettings(ctx context.Context) (service.PaymentSettings, error)
	SetPaymentSettings(ctx context.Context, notifyBaseURL string) error
	HandleWebhook(ctx context.Context, code string, in provider.Inbound) (provider.AckOutput, error)
	ListProviders(ctx context.Context) ([]service.ProviderView, error)
	DeletedProviders(ctx context.Context) ([]service.ProviderView, error)
	DeleteProvider(ctx context.Context, code string) (string, error)
	PreviewDeleteProvider(ctx context.Context, code string) (service.ProviderDeletePreview, error)
	CreateProvider(ctx context.Context, in service.CreateProviderInput) (service.ProviderWriteResult, error)
	UpdateProvider(ctx context.Context, code string, in service.ProviderSettings) (service.ProviderWriteResult, error)
	ToggleProvider(ctx context.Context, code string, enabled, acceptingNew bool) error
	SetProviderRoutingRole(ctx context.Context, code, role string) error
	ReorderProviders(ctx context.Context, codes []string) error
	TestProvider(ctx context.Context, code string, in *service.ProviderSettings) (service.ProviderTestResult, error)
	ListLatePayments(ctx context.Context, status string, limit, offset int) (service.LateList, error)
	ApplyLatePayment(ctx context.Context, caseID uuid.UUID, reason string) (uuid.UUID, error)
	MarkLateRefunded(ctx context.Context, caseID uuid.UUID, reason string) (uuid.UUID, error)
}

var _ Service = (*service.Service)(nil)
var _ route.Module = (*Handler)(nil)

// Handler 是 payment 模块的 HTTP 入口。
type Handler struct {
	svc Service
	lim *ratelimit.Limiter
}

// WebhookPerIPPerMin 是渠道回调每个来源 IP 每分钟的上限。渠道正常重试远低于这个数，
// 只为挡住刷验签失败的请求。非严格模式：Redis 故障时放行，不让限流挡掉真回调。
const WebhookPerIPPerMin = 120

// New 构造 Handler；lim 为 nil 时回调不限流（只用于测试）。
func New(svc Service, lim *ratelimit.Limiter) *Handler { return &Handler{svc: svc, lim: lim} }

// CreateProviderScope 是新建渠道的幂等作用域。
const CreateProviderScope = "payment_provider_create"

// UpdateProviderScope 是编辑渠道的幂等作用域。
const UpdateProviderScope = "payment_provider_update"

// DeleteProviderScope 是删除支付渠道的幂等作用域。
const DeleteProviderScope = "payment_provider_delete"

// ApplyLateScope 是挂账转入余额的幂等作用域。
const ApplyLateScope = "late_payment_apply"

// RefundLateScope 是挂账标记渠道已原路退款的幂等作用域。
const RefundLateScope = "late_payment_refund"

// RegisterPublic 注册用户端路由。
func (h *Handler) RegisterPublic(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/payment-methods", k.RequireAuth, h.paymentMethods)
	// 分销分站上的客户免登录选支付方式：同一份列表（不含余额），按来源 IP 限频
	v1.GET("/shop/pay-methods", h.shopLimit(), h.paymentMethods)
	v1.GET("/webhooks/payments/:provider", h.paymentWebhook)
	v1.POST("/webhooks/payments/:provider", h.paymentWebhook)
}

// shopLimit 是分站支付方式列表的限频（没有 Limiter 时放行，单测用）。
func (h *Handler) shopLimit() gin.HandlerFunc {
	if h.lim == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return h.lim.Middleware(ratelimit.Dimension{Rule: ratelimit.PerMinute("payment_shop_methods_ip", 30).StrictMode(), Key: ratelimit.ByIP})
}

// RegisterAdmin 注册后台路由。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/payment-providers", k.RequireAuth, h.listProviders)
	v1.POST("/payment-providers/:code/toggle", k.RequireAuth, h.toggleProvider)
	v1.PUT("/payment-providers/:code/routing-role", k.RequireAuth, h.setProviderRoutingRole)
	v1.POST("/payment-providers/order", k.RequireAuth, h.reorderProviders)
	v1.POST("/payment-providers", k.RequireAuth, k.Idempotency(CreateProviderScope), h.createProvider)
	v1.PUT("/payment-providers/:code", k.RequireAuth, k.Idempotency(UpdateProviderScope), h.updateProvider)
	v1.POST("/payment-providers/:code/test", k.RequireAuth, h.testProvider)
	v1.DELETE("/payment-providers/:code", k.RequireAuth, k.Idempotency(DeleteProviderScope), h.deleteProvider)
	v1.GET("/payment-providers/:code/delete-preview", k.RequireAuth, h.providerDeletePreview)
	v1.GET("/late-payments", k.RequireAuth, h.listLatePayments)
	v1.POST("/late-payments/:id/apply-to-balance", k.RequireAuth, k.Idempotency(ApplyLateScope), h.applyLatePayment)
	v1.POST("/late-payments/:id/mark-refunded", k.RequireAuth, k.Idempotency(RefundLateScope), h.markLateRefunded)
	v1.GET("/payment-settings", k.RequireAuth, h.getPaymentSettings)
	v1.PUT("/payment-settings", k.RequireAuth, h.putPaymentSettings)
}
