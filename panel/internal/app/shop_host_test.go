package app

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	resellersvc "github.com/aegispanel/aegis/internal/module/reseller/service"
	"github.com/aegispanel/aegis/internal/pkg/domainrole"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

func TestShopGateway(t *testing.T) {
	const name = "store.example.test"
	owner := uuid.New()
	e := gin.New()
	e.Use(httpx.Errors(), shopHost(func(_ context.Context, host string) (resellersvc.ShopBinding, error) {
		if host == name {
			return resellersvc.ShopBinding{Owner: owner, Host: name, Challenge: uuid.New()}, nil
		}
		return resellersvc.ShopBinding{}, nil
	}, nil))
	for _, tc := range []struct {
		method, path, host, header string
		status                     int
	}{
		{"GET", "/redeem", name, name, 204}, {"GET", "/import", name, name, 204}, {"POST", "/v1/redeem/preview", name, name, 204}, {"POST", "/v1/redeem", name, name, 204},
		{"GET", "/shop", name, name, 204}, {"GET", "/v1/shop", name, name, 204}, {"GET", "/v1/shop/pay-methods", name, name, 204},
		{"POST", "/v1/shop/orders", name, name, 204}, {"POST", "/v1/shop/orders/0d9f3c1e-7a2b-4c5d-8e6f-1a2b3c4d5e6f/pay", name, name, 204},
		{"POST", "/v1/shop/orders/not-a-uuid", name, name, 404}, {"POST", "/v1/shop/orders/0d9f3c1e-7a2b-4c5d-8e6f-1a2b3c4d5e6f/cancel", name, name, 404},
		{"GET", "/v1/shop/orders/0d9f3c1e-7a2b-4c5d-8e6f-1a2b3c4d5e6f", name, name, 404},
		{"GET", "/v1/me", name, name, 404}, {"POST", "/v1/redeem/holder", name, name, 404}, {"GET", "/redeem", "other.example.test", name, 404}, {"GET", "/redeem", "off.example.test", "off.example.test", 404},
	} {
		if tc.status == 204 || tc.path != "/redeem" {
			e.Handle(tc.method, tc.path, func(c *gin.Context) {
				s, ok := domainrole.CurrentShop(c)
				if !ok || s.Owner != owner {
					t.Error("缺失分店信息")
				}
				c.Status(204)
			})
		}
		req := httptest.NewRequest(tc.method, "https://"+tc.host+tc.path, nil)
		req.Header.Set("X-Pandora-Shop", tc.header)
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%s %s got %d", tc.host, tc.path, w.Code)
		}
	}
}
