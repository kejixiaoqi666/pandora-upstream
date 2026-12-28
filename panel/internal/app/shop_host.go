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

// 店铺虚拟主机只提供兑换、临时导入与分站，不能作为主站、订阅拉取或旧卡找回的别名。
func shopHost(resolve func(context.Context, string) (resellersvc.ShopBinding, error), sealer *crypto.Sealer) gin.HandlerFunc {
	return func(c *gin.Context) {
		host := c.GetHeader("X-Pandora-Shop")
		if host == "" {
			return
		}
		switch c.Request.Method + " " + c.Request.URL.Path {
		case "GET /redeem", "GET /import", "POST /v1/redeem", "POST /v1/redeem/preview",
			"GET /shop", "GET /v1/shop", "GET /v1/shop/pay-methods", "POST /v1/shop/renew/lookup", "POST /v1/shop/orders":
		default:
			if !shopOrderPath(c.Request.Method, c.Request.URL.Path) {
				httpx.NoRoute(c)
				return
			}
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

// shopOrderPath 是分站的付款与查单：POST /v1/shop/orders/<uuid>[/pay]。
func shopOrderPath(method, path string) bool {
	rest, ok := strings.CutPrefix(path, "/v1/shop/orders/")
	if !ok || method != "POST" {
		return false
	}
	id, tail, _ := strings.Cut(rest, "/")
	_, err := uuid.Parse(id)
	return err == nil && (tail == "" || tail == "pay") && !strings.Contains(rest, "//")
}
