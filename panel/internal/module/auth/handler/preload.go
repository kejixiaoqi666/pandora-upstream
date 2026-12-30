package handler

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/module/auth/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// 冷启动的 refresh 顺带回首屏数据：用户端已登录时刷新页面，入口页最前面的脚本按停在哪一页发
// POST v1/auth/refresh?preload=<取值>，这里换出令牌后以这枚新令牌的身份取一次那一页的首屏数据，与令牌一起回去，
// 前端省掉「refresh 回来再取数据」那一轮往返。数据与对应的 GET 接口是同一个 DTO（由属主模块的 handler 给）：
//   - subscriptions：「我的套餐」，同 GET v1/me/subscriptions，回在 me_subscriptions
//   - pending_orders：订单页顶上的待支付单，同 GET v1/orders?status=pending_payment，回在 pending_orders；
//     页面第一次画就知道有没有待支付，不用先画骨架、数据到了再把下面的列表顶下去
// 能拿到它的人本来就拿到了同一会话的 access，不放宽任何权限；取不到只记日志、照旧只回令牌，前端自己再取。
// 只在用户端；后台和别的时机（401 后重放、其它标签页登录后跟上）的 refresh 不带参数，响应不变。

// Preload 以 ctx 里的主体取首屏数据，返回值原样写进响应。
type Preload func(ctx context.Context) (any, error)

// preload 认得的取值，各对应 refreshResponse 里的一项。
const (
	PreloadSubscriptions = "subscriptions"
	PreloadPendingOrders = "pending_orders"
)

// preloadTimeout 是顺带取数据的时限：超时就只回令牌，不让首屏数据拖慢登录恢复。
const preloadTimeout = 2 * time.Second

// UsePreload 接上 preload=name 时的读取；没接上（单测、后台）的取值被忽略。
func (h *Handler) UsePreload(name string, p Preload) {
	if h.preload == nil {
		h.preload = map[string]Preload{}
	}
	h.preload[name] = p
}

// refreshResponse 是 refresh 的响应：令牌三项，带 preload 时多一项与对应 GET 接口同形的正文。
type refreshResponse struct {
	tokenResponse
	MeSubscriptions any `json:"me_subscriptions,omitempty"`
	PendingOrders   any `json:"pending_orders,omitempty"`
}

// refreshOut 拼 refresh 的响应：令牌，加上按请求顺带取的首屏数据。
func (h *Handler) refreshOut(c *gin.Context, aud string, t service.Tokens) refreshResponse {
	out := refreshResponse{tokenResponse: tokenOut(t)}
	name := c.Query("preload")
	v := h.preloadFor(c, aud, name, t.AccessToken)
	switch name {
	case PreloadSubscriptions:
		out.MeSubscriptions = v
	case PreloadPendingOrders:
		out.PendingOrders = v
	}
	return out
}

// preloadFor 按请求取首屏数据；不该取或取不到时返回 nil。
func (h *Handler) preloadFor(c *gin.Context, aud, name, access string) any {
	load := h.preload[name]
	if aud != authn.AudiencePublic || load == nil {
		return nil
	}
	// 时限包住新令牌校验与取数两步；到点就算取回了也不用（下游可能吞掉超时错误）
	ctx, cancel := context.WithTimeout(c.Request.Context(), preloadTimeout)
	defer cancel()
	p, err := h.svc.Authenticate(ctx, aud, access)
	if err != nil {
		plog.From(ctx).Warn("refresh 顺带取首屏数据：新令牌校验失败", zap.String("preload", name), zap.Error(err))
		return nil
	}
	v, err := load(authn.With(ctx, p))
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		plog.From(ctx).Warn("refresh 顺带取首屏数据失败，只回令牌", zap.String("preload", name), zap.Error(err))
		return nil
	}
	return v
}
