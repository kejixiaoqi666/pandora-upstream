package handler

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
)

// 旧版订阅地址兼容（迁入 Xboard 用户用）：Xboard 的订阅链接是 `<路径>/api/v1/client/subscribe?token=<令牌>`，
// 迁入的凭据保留了原令牌，所以旧链接只需要补上前缀、走与 `/:prefix/:token` 同一条拉取（同样的防御、限流、伪装 404）。
// 入口挂在订阅域名上（domainrole 把这条路径归为订阅类）；用户原来的订阅网关把请求转发到这里即可。
//
// 缺省关：令牌在查询串里（会进沿途的访问日志），路径本身又是 Xboard 的指纹，只有从 Xboard 迁入的站点才需要。
// 由发布开关 release.subscription.legacy_link 控制（迁移 00186：库里有从 Xboard 迁入的数据就种成开，新装的库种成关；后台「安全 → 开关」可改），
// 挂在公开引擎的 NoRoute 上（LegacyNoRoute），不注册成路由。
const legacySubscribePath = "/api/v1/client/subscribe"

// legacyMaxToken 是旧令牌的长度上限：Xboard 的令牌是 32 位，留足余量，超长的当作无效。
const legacyMaxToken = 128

// LegacyNoRoute 是公开引擎的 NoRoute 链：旧版订阅地址（开关开着、GET）补上前缀后走与 `/:prefix/:token` 同一条拉取，
// 其余请求全部交给 fallback（引擎原来的「没有这条路由」：404 信封并记进探测路径统计）。
// 旧地址不注册成路由：注册了，gin 的 HandleMethodNotAllowed 会对 PROPFIND 这类没注册的方法回 405 或带出 Allow 头，
// 关着时也能和没注册的路径分出来。放在 NoRoute 里，关着时它就是一条没注册的路径，任何方法都一样。
func (h *Handler) LegacyNoRoute(fallback gin.HandlerFunc) []gin.HandlerFunc {
	return []gin.HandlerFunc{h.legacyGate(fallback), h.legacyParams, h.guardCheck(true, h.blockDecoy, h.honeypot), h.limit(
		ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_pull_ip", h.pullPerMinPerIP), Key: ratelimit.ByIP},
		ratelimit.Dimension{Rule: ratelimit.PerMinute("sub_pull_net", 8*h.pullPerMinPerIP), Key: ratelimit.ByIPPrefix},
	), h.subscribe}
}

// legacyGate 只放行「路径是旧版订阅地址、方法是 GET、开关开着」的请求；别的都交给 fallback，不进令牌检查、防御与限流。
// 读开关走 settings 的进程内缓存，不是每个请求查库；出错按关闭处理并记 ERROR。
func (h *Handler) legacyGate(fallback gin.HandlerFunc) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx := c.Request.Context()
		on := c.Request.URL.Path == legacySubscribePath && c.Request.Method == http.MethodGet
		if on {
			var err error
			if on, err = h.svc.LegacyLinkEnabled(ctx); err != nil {
				plog.From(ctx).Error("读旧版订阅地址的开关失败，按关闭处理", zap.Error(err))
				on = false
			}
		}
		if on {
			c.Next()
			return
		}
		c.Abort()
		fallback(c)
	}
}

// legacyParams 把查询串里的 token 与配置的路径前缀填成路由参数，之后与 `/:prefix/:token` 完全一样。
func (h *Handler) legacyParams(c *gin.Context) {
	token := c.Query("token")
	if token == "" || len(token) > legacyMaxToken {
		c.Abort()
		h.blockDecoy(c)
		return
	}
	prefix, err := h.svc.PathPrefix(c.Request.Context())
	if err != nil {
		c.Abort()
		httpx.Fail(c, err)
		return
	}
	c.Params = gin.Params{{Key: "prefix", Value: prefix}, {Key: "token", Value: token}}
	c.Next()
}
