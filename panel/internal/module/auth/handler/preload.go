package handler

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// 冷启动的 refresh 顺带回首屏数据：用户端已登录时刷新「我的套餐」，入口页最前面的脚本发
// POST v1/auth/refresh?preload=subscriptions，这里换出令牌后以这枚新令牌的身份取一次「我的套餐」，与令牌一起回去，
// 前端省掉「refresh 回来再取套餐」那一轮往返。数据与 GET v1/me/subscriptions 是同一个 DTO（由 subscription 的 handler 给）。
// 能拿到它的人本来就拿到了同一会话的 access，不放宽任何权限；取不到只记日志、照旧只回令牌，前端自己再取。
// 只在用户端；后台和别的时机（401 后重放、其它标签页登录后跟上）的 refresh 不带参数，响应不变。

// Preload 以 ctx 里的主体取首屏数据，返回值原样写进响应。
type Preload func(ctx context.Context) (any, error)

// preloadTimeout 是顺带取数据的时限：超时就只回令牌，不让首屏数据拖慢登录恢复。
const preloadTimeout = 2 * time.Second

// UsePreload 接上「我的套餐」的读取；没接上（单测、后台）时 preload 参数被忽略。
func (h *Handler) UsePreload(p Preload) { h.preload = p }

// refreshResponse 是 refresh 的响应：令牌三项，带 preload 时多一项与 GET v1/me/subscriptions 同形的正文。
type refreshResponse struct {
	tokenResponse
	MeSubscriptions any `json:"me_subscriptions,omitempty"`
}

// preloadFor 按请求取首屏数据；不该取或取不到时返回 nil。
func (h *Handler) preloadFor(c *gin.Context, aud, access string) any {
	if aud != authn.AudiencePublic || h.preload == nil || c.Query("preload") != "subscriptions" {
		return nil
	}
	// 时限包住新令牌校验与取数两步；到点就算取回了也不用（下游可能吞掉超时错误）
	ctx, cancel := context.WithTimeout(c.Request.Context(), preloadTimeout)
	defer cancel()
	p, err := h.svc.Authenticate(ctx, aud, access)
	if err != nil {
		plog.From(ctx).Warn("refresh 顺带取套餐：新令牌校验失败", zap.Error(err))
		return nil
	}
	v, err := h.preload(authn.With(ctx, p))
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		plog.From(ctx).Warn("refresh 顺带取套餐失败，只回令牌", zap.Error(err))
		return nil
	}
	return v
}
