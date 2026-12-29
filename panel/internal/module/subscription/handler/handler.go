// Package handler 是 subscription 模块的 HTTP 层：订阅链接拉取、链接列表与换链接、线路预览、按日用量，
// 用户端「我的套餐」与改名，后台加时长、加本期流量、手动重置流量、改设备数，
// 以及订阅域名分组与探测（用户端票据、探测页、上报、公开探测接口）。只做参数绑定与校验、调 service、写响应。
package handler

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// 后台写操作的幂等作用域。
const (
	ExtendIdempotencyScope       = "subscription_admin_extend"
	TrafficGrantIdempotencyScope = "subscription_admin_traffic_grant"
	TrafficResetIdempotencyScope = "traffic_manual_reset"
)

// renamePerMinute 是用户端改名按账号每分钟的次数上限。
const renamePerMinute = 10

// orderPerMinute 是用户端给自己几份排顺序按账号每分钟的次数上限（拖一次、撤销一次各算一次）。
const orderPerMinute = 30

// linkCopiedPerMinute 是用户端上报「复制了订阅链接」按账号每分钟的次数上限（审计表只追加，挡住刷写）。
const linkCopiedPerMinute = 20

// importOpensPerHour 是用户端开导入窗口按账号每小时的次数上限（每次写一条审计）。
const importOpensPerHour = 30

// Service 是 handler 用到的 subscription service 方法；*service.Service 实现它。
type Service interface {
	AdminFindResellerIDs(context.Context, string) ([]service.ResellerLookupItem, error)
	MySubscriptions(ctx context.Context) (service.MySubscriptions, error)
	MyLinkedSubscription(ctx context.Context) (service.ResellerItem, bool, error)
	SetMyLabel(ctx context.Context, subID uuid.UUID, label *string) (service.LabelResult, error)
	SetMyOrder(ctx context.Context, ids []uuid.UUID) error
	NoteLinkCopied(ctx context.Context, subID uuid.UUID) error
	AdminExtend(ctx context.Context, subID uuid.UUID, days int, reason string) (service.AdminExtendResult, error)
	AdminGrantTraffic(ctx context.Context, subID uuid.UUID, bytes int64, reason string) (service.AdminTrafficGrantResult, error)
	AdminResetTraffic(ctx context.Context, subID uuid.UUID, note string) (int64, error)
	Pull(ctx context.Context, req service.PullRequest) (service.PullResult, error)
	PathPrefix(ctx context.Context) (string, error)
	LegacyLinkEnabled(ctx context.Context) (bool, error)
	ImportPage(ctx context.Context, req service.ImportRequest) (service.ImportView, error)
	NoteImportView(ctx context.Context, device string)
	NoteImportEvent(ctx context.Context, prefix, token, event string)
	ImportStats(ctx context.Context, days int) ([]service.ImportDay, error)
	Decoy(ctx context.Context, req service.DecoyRequest) (service.PullResult, error)
	ResolveDoH(ctx context.Context, req service.DoHRequest) ([]byte, error)
	MyLinks(ctx context.Context) ([]service.Link, error)
	MyRotate(ctx context.Context, subID uuid.UUID) (string, error)
	MyOpenImport(ctx context.Context, subID uuid.UUID) (service.ImportWindow, error)
	MyNodes(ctx context.Context, subID uuid.UUID) ([]service.NodePreview, error)
	MyUsage(ctx context.Context, subID uuid.UUID, days int) (service.DailyUsage, error)
	AdminRotate(ctx context.Context, subID uuid.UUID, reason string) (service.AdminRotateResult, error)
	AdminTerminate(ctx context.Context, subID uuid.UUID, reason string) (service.AdminRotateResult, error)
	AdminReveal(ctx context.Context, subID uuid.UUID, reason string) (service.AdminRevealResult, error)
	AdminSetQuotaLimit(ctx context.Context, subID uuid.UUID, metric, period string, limit *int64, reason string) error
	// AdminAdjust 是后台改套餐、每期流量、已用、到期、限速、设备数、备注的唯一入口（4.7 起单项接口已删）
	AdminAdjust(ctx context.Context, subID uuid.UUID, a service.AdminAdjustment) ([]string, error)
	InactivityService
	DomainService
	DoHKeyService
	NodeGrantService
}

var _ Service = (*service.Service)(nil)
var (
	_ route.Module     = (*Handler)(nil)
	_ route.RootModule = (*Handler)(nil)
)

// Guard 是防御中心的判定面：返回 "pass" 放行、"block" 拦下（回与失败同形的页面）、"honeypot" 给假订阅；
// 监控模式下命中也只返回 "pass"。*securitysvc.Service 满足。
type Guard interface {
	Check(ctx context.Context, scope, ip, userAgent, token string) string
	// CheckPull 判定订阅拉取：在 Check 之上多拒空 UA 与链接预览（只给拉取路由用，私有 DoH 走 Check）
	CheckPull(ctx context.Context, ip, userAgent, token string) (decision string, delivered func())
	// CheckImportPage 同 CheckPull，只是不按链接预览拒收：浏览器打开订阅链接看的是导入页，没有节点
	CheckImportPage(ctx context.Context, ip, userAgent, token string) (decision string, delivered func())
	// NoteDenied 记一次令牌不存在或已失效的拉取（猜链接检测用）
	NoteDenied(ctx context.Context, ip, token string)
	// NoteProbe 记一次打到订阅路径形状上的探测（前缀不是订阅前缀），只统计净化后的路径（探测路径统计用）
	NoteProbe(ctx context.Context, ip, ua, rawPath string)
}

// 防御中心 Check 的返回值（与 guard 模块的 Decision* 同值）。
const (
	guardBlock    = "block"
	guardHoneypot = "honeypot"
)

// guardScope 是订阅拉取在防御中心里的范围名（与 guard 模块的 ScopeSubscription 同值）。
const guardScope = "subscription"

// Handler 是 subscription 模块的 HTTP 入口。
type Handler struct {
	svc   Service
	guard Guard              // nil 时不接防御（单测用）
	lim   *ratelimit.Limiter // nil 时不挂限流（单测用）
	// pullPerMinPerIP 是订阅拉取按来源 IP 每分钟的上限（配置 ratelimit.ip_per_min）；网段上限是它的 8 倍
	pullPerMinPerIP int
	// importShell 是构建出的导入页（import_page.go）；nil 时浏览器打开链接也按普通拉取回配置
	importShell []byte
}

// UseGuard 接上防御中心；订阅拉取与私有 DoH 在限流之前先过它。
func (h *Handler) UseGuard(g Guard) { h.guard = g }

// UseImportPage 接上前端构建出的导入页（嵌在用户端产物里的 import.html）。没构建（仓库里的占位产物）或形状不对时
// 不接、返回原因，浏览器打开订阅链接就和 App 一样拿到配置；不挡启动。
func (h *Handler) UseImportPage(shell []byte) error {
	if err := checkImportShell(shell); err != nil {
		return err
	}
	h.importShell = shell
	return nil
}

type pullDeliveredKey struct{}

// guardCheck 返回挂在订阅入口前的防御中间件；被拦时调 onBlock 写响应（与该入口失败时同形，不露出被拦这件事）。
// pull 为真是订阅拉取路由（走 CheckPull，多看空 UA 与链接预览）；私有 DoH 传假（客户端多不带 UA，不能按 UA 拒）。
func (h *Handler) guardCheck(pull bool, onBlock, onHoneypot gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		if h.guard != nil {
			ctx := c.Request.Context()
			// 与认证同样去掉扩展名：防御中心按令牌哈希记黑名单与额度，原样传 .yaml 就成了另一个令牌
			ip, ua, token := reqmeta.From(ctx).IP, c.Request.UserAgent(), service.TrimTokenExt(c.Param("token"))
			decision := ""
			if pull {
				var delivered func()
				check := h.guard.CheckPull
				if h.servesImportPage(c) {
					check = h.guard.CheckImportPage
				}
				decision, delivered = check(ctx, ip, ua, token)
				if delivered != nil {
					c.Set(pullDeliveredKey{}, delivered)
				}
			} else {
				decision = h.guard.Check(ctx, guardScope, ip, ua, token)
			}
			switch decision {
			case guardBlock:
				c.Abort()
				onBlock(c)
				return
			case guardHoneypot:
				c.Abort()
				onHoneypot(c)
				return
			}
		}
		c.Next()
	}
}

// New 构造 Handler；pullPerMinPerIP 见 Handler。
func New(svc Service, lim *ratelimit.Limiter, pullPerMinPerIP int) *Handler {
	return &Handler{svc: svc, lim: lim, pullPerMinPerIP: pullPerMinPerIP}
}

// limit 挂限流；没有 Limiter 时放行。
func (h *Handler) limit(dims ...ratelimit.Dimension) gin.HandlerFunc {
	if h.lim == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return h.lim.Middleware(dims...)
}

// byAccount 以登录主体的用户 ID 为限流键。
func byAccount(c *gin.Context) (string, bool) {
	p, ok := authn.FromGin(c)
	if !ok {
		return "", false
	}
	return p.UserID.String(), true
}

// RegisterPublic 注册用户端路由。
func (h *Handler) RegisterPublic(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/me/subscriptions", k.RequireAuth, h.mySubscriptions)
	// 分销挂靠账号：只读看分销商替他开的那一份
	v1.GET("/me/linked-subscription", k.RequireAuth, h.myLinkedSubscription)
	// 改名不影响节点下发，按账号每分钟 10 次
	v1.PATCH("/me/subscriptions/:id", k.RequireAuth,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_rename", renamePerMinute), Key: byAccount}),
		h.renameSubscription)
	// 给自己几份排顺序：整份覆盖，同值重发无副作用，回 204
	v1.PUT("/me/subscriptions/order", k.RequireAuth,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_order", orderPerMinute), Key: byAccount}),
		h.orderSubscriptions)
	// 复制订阅链接的审计：用户端复制成功后上报，只记谁复制了哪一份，回 204
	v1.POST("/me/subscriptions/:id/link-copied", k.RequireAuth,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_link_copied", linkCopiedPerMinute), Key: byAccount}),
		h.linkCopied)
	v1.GET("/me/subscription-links", k.RequireAuth, h.mySubscriptionLinks)
	// 订阅导入限时：点「添加到 App / 复制链接」开这一份的导入窗口，按账号每小时 30 次
	v1.POST("/me/subscriptions/:id/import-open", k.RequireAuth,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerWindow("sub_import_open", importOpensPerHour, time.Hour), Key: byAccount}),
		h.openImport)
	// 换链接按份限频：每份间隔 10 分钟、每份每天 5 次，加按账号每天 20 次（rotateLimit）
	v1.POST("/me/subscriptions/:id/rotate", k.RequireAuth, h.rotateLimit(), h.rotateSubscriptionLink)
	v1.GET("/me/subscriptions/:id/nodes", k.RequireAuth, h.mySubscriptionNodes)
	v1.GET("/me/subscriptions/:id/usage", k.RequireAuth, h.mySubscriptionUsage)
	// 长期未用被系统暂停的，用户自己点恢复（同值重发回 409）
	v1.POST("/me/subscriptions/:id/resume", k.RequireAuth, h.myResume)
	h.registerPublicGrants(v1, k)
	// 订阅域名探测：用户端登录后领票据（按账号每小时 6 次），隐藏 iframe 打开探测页，探测页凭票据上报（票据鉴权，按 IP 限流）
	v1.POST("/sub-probe/ticket", k.RequireAuth,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerWindow("sub_probe_ticket", probeTicketsPerHour, time.Hour), Key: byAccount}),
		h.probeTicket)
	v1.GET("/sub-probe/frame", h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_probe_frame_ip", probeFramePerMinute), Key: ratelimit.ByIP}), h.probeFrame)
	v1.POST("/sub-probe/report", h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_probe_report_ip", probeReportPerMinute), Key: ratelimit.ByIP}), h.probeReport)
	// 公开探测接口：订阅域名上浏览器跨源 GET/HEAD，只回 204；CORS 头先于限流写（429 也带）
	subProbeLimit := h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_probe_ip", subProbePerMinute), Key: ratelimit.ByIP})
	v1.GET("/sub-probe", h.probeCORS, subProbeLimit, h.subProbe)
	v1.HEAD("/sub-probe", h.probeCORS, subProbeLimit, h.subProbe)
}

// RegisterAdmin 注册后台路由。加时长、加流量每执行一次多一份，要独立的幂等作用域。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/reseller/subscription-lookup", k.RequireAuth, h.lookupResellerID)
	// 管理员自己的订阅链接（后台账号菜单「我的订阅」）：与用户端同一个 handler，按登录主体取本人名下的订阅，不是「复制别人的」，不写查看审计
	v1.GET("/me/subscription-links", k.RequireAuth, h.mySubscriptionLinks)
	v1.POST("/subscriptions/:id/extend", k.RequireAuth, k.Idempotency(ExtendIdempotencyScope), h.adminExtend)
	// 加本期流量：路径沿用前端在用的 /traffic-pack
	v1.POST("/subscriptions/:id/traffic-pack", k.RequireAuth, k.Idempotency(TrafficGrantIdempotencyScope), h.adminGrantTraffic)
	v1.POST("/subscriptions/:id/traffic-reset", k.RequireAuth, k.Idempotency(TrafficResetIdempotencyScope), h.adminResetTraffic)
	// 换掉别人的链接会让他所有设备断开；不是「多一份」的操作，不挂幂等
	v1.POST("/subscriptions/:id/rotate", k.RequireAuth, h.adminRotateLink)
	v1.POST("/subscriptions/:id/terminate", k.RequireAuth, h.adminTerminate)
	// 二次开发：后台查看订阅地址（写审计，原因选填）
	v1.POST("/subscriptions/:id/reveal", k.RequireAuth, h.adminRevealLink)
	v1.POST("/subscriptions/:id/quota", k.RequireAuth, h.adminSetQuotaLimit)
	// 「调整」表单：一次提交多项，一个事务、逐项审计；同值的项不写，不挂幂等。
	// 换套餐、改到期、每期流量、限速、设备数只有这一个入口（4.7，用户 2026-11-12 定，单项路由已删）
	v1.POST("/subscriptions/:id/adjust", k.RequireAuth, h.adminAdjust)
	// 订阅域名分组：整份替换，影响之后新生成的所有订阅链接；保存写审计（在 service）
	v1.GET("/subscription-domains", k.RequireAuth, h.adminDomains)
	v1.PUT("/subscription-domains", k.RequireAuth, h.adminSaveDomains)
	v1.GET("/subscription-import-stats", k.RequireAuth, h.adminImportStats)
	// 站点级 DoH 密钥：新建返回一次性明文，标签唯一（重发回 409），不挂幂等；改限额、吊销同值重发结果一样
	v1.GET("/doh-keys", k.RequireAuth, h.adminDoHKeys)
	v1.POST("/doh-keys", k.RequireAuth, h.adminCreateDoHKey)
	v1.PATCH("/doh-keys/:id", k.RequireAuth, h.adminUpdateDoHKey)
	v1.POST("/doh-keys/:id/revoke", k.RequireAuth, h.adminRevokeDoHKey)
	h.registerAdminGrants(v1, k)
	h.registerAdminInactivity(v1, k)
}

// RegisterRoot 注册订阅链接拉取 GET /:prefix/:token：公开、不在 /v1 下（链接里出现 /v1/subscribe 这样的字样等于自带指纹）。
// 前缀写在每条链接里、不是秘密，所以按来源 IP 与网段限流（限流键 pub_ip、pub_net），挡住拿前缀乱试令牌对库的放大。
func (h *Handler) RegisterRoot(r gin.IRoutes) {
	r.GET("/import", h.limit(
		ratelimit.Dimension{Rule: ratelimit.PerMinute("shop_import_ip", h.pullPerMinPerIP), Key: ratelimit.ByIP},
	), h.shopImport, h.guardCheck(true, h.blockDecoy, h.honeypot), h.importPage)
	r.GET("/:prefix/:token", h.guardCheck(true, h.blockDecoy, h.honeypot), h.limit(
		ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_pull_ip", h.pullPerMinPerIP), Key: ratelimit.ByIP},
		ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_pull_net", 8*h.pullPerMinPerIP), Key: ratelimit.ByIPPrefix},
	), h.subscribe)
	// 旧版订阅地址兼容不在这里注册：挂在公开引擎的 NoRoute 上（LegacyNoRoute，legacy.go）
	// 私有 DoH：订阅链接 + /dns-query，给订阅里的伪装域名解析真实入口（GET ?dns= 与 POST 都按 RFC 8484）
	doh := h.limit(
		ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_doh_ip", 4*h.pullPerMinPerIP), Key: ratelimit.ByIP},
		ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_doh_net", 32*h.pullPerMinPerIP), Key: ratelimit.ByIPPrefix},
	)
	// 导入页的点击统计（页面脚本 sendBeacon）：只记数，任何情况回 204
	r.POST("/:prefix/:token/e", h.limit(
		ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_import_ev_ip", 30), Key: ratelimit.ByIP},
	), h.importEvent)
	blockDoH := h.guardCheck(false, httpx.NoRoute, httpx.NoRoute)
	r.GET("/:prefix/:token/dns-query", blockDoH, doh, h.doh)
	r.POST("/:prefix/:token/dns-query", blockDoH, doh, h.doh)
}

// utc 把时间转成 UTC 输出。
func utc(t time.Time) time.Time { return t.UTC() }

// utcPtr 把可空时间转成 UTC 输出。
func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// noteDenied 把一次令牌无效的拉取告诉防御中心（猜链接检测）。
func (h *Handler) noteDenied(c *gin.Context) {
	if h.guard != nil {
		ctx := c.Request.Context()
		if !isSubPrefix(c.Param("prefix")) {
			// 第一段不是订阅前缀：这是别的探测（/phpmyadmin/x 之类）撞进了两段路径，记进探测路径统计，不当作猜令牌
			h.guard.NoteProbe(ctx, reqmeta.From(ctx).IP, c.Request.UserAgent(), c.Request.URL.Path)
			return
		}
		h.guard.NoteDenied(c.Request.Context(), reqmeta.From(c.Request.Context()).IP, service.TrimTokenExt(c.Param("token")))
	}
}

// isSubPrefix 判断路径第一段是不是订阅前缀的形状（12 位十六进制）。
func isSubPrefix(s string) bool {
	if len(s) != 12 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func (h *Handler) lookupResellerID(c *gin.Context) {
	rows, err := h.svc.AdminFindResellerIDs(c.Request.Context(), c.Query("q"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, rows)
}
