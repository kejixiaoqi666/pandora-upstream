// Package handler 是 settings 模块的 HTTP 层：站点设置、降级开关与用户端 site-config，以及开关中间件。
package handler

import (
	"context"

	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Settings 是 handler 用到的 settings service 方法；*service.Service 实现它。
type Settings interface {
	Site(ctx context.Context) (service.Site, error)
	SetSite(ctx context.Context, u service.SiteUpdate) error
	// SiteURLFallback 是配置的 public_base_url：主域名一栏留空时用它
	SiteURLFallback() string
	// 通信域名（节点连面板的域名）：NodeURL 是生效值，NodeURLStored 是后台存的（空 = 用配置值）
	NodeURL(ctx context.Context) string
	NodeURLStored(ctx context.Context) string
	// 节点通道的传输优先序（grpc / websocket / https 的排列）
	NodeTransportOrder(ctx context.Context) ([]string, error)
	// SetDomains 一次保存通信域名与传输优先序（给了哪项改哪项，同一事务）
	SetDomains(ctx context.Context, nodeURL *string, transportOrder *[]string) error
	RegistrationPolicy(ctx context.Context) (service.Registration, error)
	MailConfigured(ctx context.Context) (bool, error)
	Switches(ctx context.Context) ([]service.Switch, error)
	SetSwitch(ctx context.Context, code string, enabled bool, reason string) error
	SwitchEnabled(ctx context.Context, code string) (bool, error)
	AddSwitchAccount(ctx context.Context, code, email string) error
	RemoveSwitchAccount(ctx context.Context, code string, userID uuid.UUID) error
	// SignupWithoutSecret 不解封人机验证 secret：本 handler 只回 has_captcha_secret
	SignupWithoutSecret(ctx context.Context) (service.Signup, error)
	SetSignup(ctx context.Context, u service.SignupUpdate) error
	SubscriptionExtrasSettings
	SubscriptionRuleGroupsSettings
	SupportRules(ctx context.Context) (service.SupportRules, error)
	SetSupportRules(ctx context.Context, u service.SupportRulesUpdate) error
	PurchaseLimits(ctx context.Context) (service.PurchaseLimits, error)
	SetPurchaseLimits(ctx context.Context, v service.PurchaseLimits) error
	OrderSource(ctx context.Context) (service.OrderSource, error)
	SetOrderSource(ctx context.Context, v service.OrderSource) error
	Retention(ctx context.Context) (service.Retention, error)
	SetRetention(ctx context.Context, v service.Retention) error
	ResellerSettings(ctx context.Context) (service.ResellerSettings, error)
	SetResellerSettings(ctx context.Context, v service.ResellerSettings) error
	Home(ctx context.Context) (service.Home, error)
	SetHome(ctx context.Context, u service.HomeUpdate) error
	Downloads(ctx context.Context) (service.Downloads, error)
	// PublicDownloads 是给用户端的读法：库里不合规的行已丢掉
	PublicDownloads(ctx context.Context) (service.Downloads, error)
	SetDownloads(ctx context.Context, apps []service.DownloadApp) error
}

var _ Settings = (*service.Service)(nil)
var _ route.Module = (*Handler)(nil)

// Handler 是 settings 模块的 HTTP 入口。
type Handler struct{ svc Settings }

// New 构造 Handler。
func New(svc Settings) *Handler {
	return &Handler{svc: svc}
}

// RegisterPublic 注册用户端路由。
func (h *Handler) RegisterPublic(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/site-config", h.siteConfig)
	v1.GET("/signup-config", h.signupConfig)
	v1.GET("/client-downloads", h.clientDownloads)
}

// RegisterAdmin 注册管理端路由。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	// 后台登录页要在登录前知道开没开人机验证（只给服务商与 site key，site key 本来就印在页面上）
	v1.GET("/login-config", h.loginConfig)
	v1.GET("/settings/site", k.RequireAuth, h.getSite)
	v1.POST("/settings/site", k.RequireAuth, h.setSite)
	v1.GET("/settings/domains", k.RequireAuth, h.getDomains)
	v1.POST("/settings/domains", k.RequireAuth, h.setDomains)
	v1.GET("/switches", k.RequireAuth, h.listSwitches)
	v1.POST("/switches/:code", k.RequireAuth, h.setSwitch)
	v1.POST("/switches/:code/accounts", k.RequireAuth, h.addSwitchAccount)
	v1.DELETE("/switches/:code/accounts/:user_id", k.RequireAuth, h.removeSwitchAccount)
	v1.GET("/settings/signup", k.RequireAuth, h.getSignup)
	v1.POST("/settings/signup", k.RequireAuth, h.setSignup)
	v1.GET("/settings/subscription", k.RequireAuth, h.getSubscriptionExtras)
	v1.POST("/settings/subscription", k.RequireAuth, h.setSubscriptionExtras)
	v1.GET("/settings/subscription/rule-groups", k.RequireAuth, h.getRuleGroups)
	v1.POST("/settings/subscription/rule-groups", k.RequireAuth, h.setRuleGroups)
	v1.GET("/settings/support", k.RequireAuth, h.getSupportRules)
	v1.POST("/settings/support", k.RequireAuth, h.setSupportRules)
	v1.GET("/settings/purchase", k.RequireAuth, h.getPurchaseLimits)
	v1.POST("/settings/purchase", k.RequireAuth, h.setPurchaseLimits)
	// 客户端识别规则：建单时按它认下单的客户端，只影响订单的来源记录
	v1.GET("/settings/order-source", k.RequireAuth, h.getOrderSource)
	v1.POST("/settings/order-source", k.RequireAuth, h.setOrderSource)
	v1.GET("/settings/reseller", k.RequireAuth, h.getResellerSettings)
	v1.POST("/settings/reseller", k.RequireAuth, h.setResellerSettings)
	v1.GET("/settings/home", k.RequireAuth, h.getHome)
	v1.POST("/settings/home", k.RequireAuth, h.setHome)
	v1.GET("/settings/downloads", k.RequireAuth, h.getDownloads)
	v1.POST("/settings/downloads", k.RequireAuth, h.setDownloads)
	v1.GET("/settings/retention", k.RequireAuth, h.getRetention)
	v1.POST("/settings/retention", k.RequireAuth, h.setRetention)
}
