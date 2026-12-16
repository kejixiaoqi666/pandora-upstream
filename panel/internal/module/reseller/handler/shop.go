package handler

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/reseller/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

type ShopService interface {
	ShopDomain(context.Context) (service.ShopDomain, error)
	PrepareShop(context.Context, string) (service.ShopDomain, error)
	VerifyShop(context.Context) (service.ShopDomain, error)
	DeleteShop(context.Context) (service.ShopDomain, error)
}

func (h *Handler) registerShop(v1 *gin.RouterGroup, k route.Kit) {
	const path = "/me/reseller/domain"
	limit := h.limit(ratelimit.Dimension{Rule: ratelimit.PerWindow("reseller_shop", 12, time.Hour), Key: byAccount})
	v1.GET(path, k.RequireAuth, func(c *gin.Context) { v, err := h.svc.ShopDomain(c.Request.Context()); shopReply(c, v, err) })
	v1.DELETE(path, k.RequireAuth, func(c *gin.Context) { v, err := h.svc.DeleteShop(c.Request.Context()); shopReply(c, v, err) })
	v1.POST(path, k.RequireAuth, limit, func(c *gin.Context) {
		var req struct {
			Host string `json:"host"`
		}
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
		v, err := h.svc.PrepareShop(c.Request.Context(), req.Host)
		shopReply(c, v, err)
	})
	v1.POST(path+"/verify", k.RequireAuth, limit, func(c *gin.Context) {
		if err := httpx.BindJSON(c, &struct{}{}); err != nil {
			httpx.Fail(c, err)
			return
		}
		v, err := h.svc.VerifyShop(c.Request.Context())
		shopReply(c, v, err)
	})
}

func shopReply(c *gin.Context, v service.ShopDomain, err error) {
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, struct {
		Host      string `json:"host"`
		Status    string `json:"status"`
		TXTName   string `json:"txt_name"`
		TXTValue  string `json:"txt_value"`
		Target    string `json:"target"`
		RedeemURL string `json:"redeem_url"`
	}{v.Host, v.Status, v.TXTName, v.TXTValue, v.Target, v.RedeemURL})
}
