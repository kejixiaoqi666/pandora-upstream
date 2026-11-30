package app

import (
	"context"
	"net"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// requireIPv4 是用户门户的「只接受 IPv4」规则（防御设置 site_require_ipv4）：开着时，IPv6 来源不能登录、注册、找回密码，
// 也不能带登录态使用面板。只挂在公开引擎上，且排在 Authenticate 之后；匿名的公开读取（页面、静态资源、订阅拉取、
// 支付回调、节点通道）不受影响，所以订阅客户端走 IPv6 照常拉取。
// ipv4Policy 是 guard 服务给这条规则的两个口：开关、被拒记账。
type ipv4Policy interface {
	RequireIPv4() bool
	RejectIPv6(ctx context.Context, ip, userAgent string, event bool)
}

func requireIPv4(g ipv4Policy) gin.HandlerFunc {
	return func(c *gin.Context) {
		meta := reqmeta.From(c.Request.Context())
		if !g.RequireIPv4() || !isIPv6(meta.IP) {
			c.Next()
			return
		}
		_, authed := authn.FromGin(c)
		attempt := c.Request.Method == http.MethodPost && strings.HasPrefix(c.Request.URL.Path, "/v1/auth/")
		if authed || attempt {
			g.RejectIPv6(c.Request.Context(), meta.IP, meta.UserAgent, attempt)
			httpx.Fail(c, errs.Newf(errs.Forbidden, "本站暂不支持 IPv6 网络访问，请切换到 IPv4 网络后再试"))
			c.Abort()
			return
		}
		c.Next()
	}
}

// isIPv6 报告 s 是不是 IPv6 地址（IPv4 映射地址按 IPv4 算）；解析不出来当作不是，不误伤。
func isIPv6(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() == nil
}
