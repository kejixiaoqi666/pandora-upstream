package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// 旧版订阅地址兼容（迁入 Xboard 用户用）：Xboard 的订阅链接是 `<路径>/api/v1/client/subscribe?token=<令牌>`，
// 迁入的凭据保留了原令牌，所以旧链接只需要补上前缀、走与 `/:prefix/:token` 同一条拉取（同样的防御、限流、伪装 404）。
// 入口挂在订阅域名上（domainrole 把这条路径归为订阅类）；用户原来的订阅网关把请求转发到这里即可。
const legacySubscribePath = "/api/v1/client/subscribe"

// legacyMaxToken 是旧令牌的长度上限：Xboard 的令牌是 32 位，留足余量，超长的当作无效。
const legacyMaxToken = 128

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
