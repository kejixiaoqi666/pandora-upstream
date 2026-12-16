package app

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	resellersvc "github.com/aegispanel/aegis/internal/module/reseller/service"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/domainrole"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// 店铺虚拟主机只提供兑换和临时导入，不能作为主站、订阅拉取或旧卡找回的别名。
func shopHost(resolve func(context.Context, string) (resellersvc.ShopBinding, error), sealer *crypto.Sealer) gin.HandlerFunc {
	return func(c *gin.Context) {
		host := c.GetHeader("X-Pandora-Shop")
		if host == "" {
			return
		}
		switch c.Request.Method + " " + c.Request.URL.Path {
		case "GET /redeem", "GET /import", "POST /v1/redeem", "POST /v1/redeem/preview":
		default:
			httpx.NoRoute(c)
			return
		}
		if !strings.EqualFold(host, c.Request.Host) || host != domainrole.HostOf(host) {
			httpx.NoRoute(c)
			return
		}
		ctx := c.Request.Context()
		owner, err := resolve(ctx, host)
		if err != nil || owner.Owner == uuid.Nil || owner.Host != host || owner.Challenge == uuid.Nil {
			httpx.NoRoute(c)
			return
		}
		domainrole.Shop{Owner: owner.Owner, Challenge: owner.Challenge, Host: host, Sealer: sealer}.Set(c)
		c.Request = c.Request.WithContext(resellersvc.WithShopOwner(ctx, owner))
	}
}
