package handler

import (
	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

// 分销设置（GET/POST v1/settings/reseller），整份写。
type resellerSettingsResponse struct {
	Enabled    bool `json:"enabled"`
	DiscountBP int  `json:"discount_bp"`
	DailyLimit int  `json:"daily_limit"`
	// GiftCardPrefix 是分销礼品卡卡密的前缀（空 = 没有前缀）
	GiftCardPrefix string `json:"gift_card_prefix"`
}

type setResellerSettingsRequest struct {
	Enabled    *bool `json:"enabled"`
	DiscountBP *int  `json:"discount_bp"`
	DailyLimit *int  `json:"daily_limit"`
	// GiftCardPrefix 不传 = 不改（整份写里唯一可省的一项，旧版后台页面不带它）
	GiftCardPrefix *string `json:"gift_card_prefix"`
}

func toResellerSettingsResponse(v service.ResellerSettings) resellerSettingsResponse {
	return resellerSettingsResponse{Enabled: v.Enabled, DiscountBP: v.DiscountBP, DailyLimit: v.DailyLimit, GiftCardPrefix: v.GiftCardPrefix}
}

func (h *Handler) getResellerSettings(c *gin.Context) {
	v, err := h.svc.ResellerSettings(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toResellerSettingsResponse(v))
}

func (h *Handler) setResellerSettings(c *gin.Context) {
	ctx := c.Request.Context()
	var req setResellerSettingsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	fields := map[string]string{}
	if req.Enabled == nil {
		fields["enabled"] = "必填"
	}
	if req.DiscountBP == nil {
		fields["discount_bp"] = "必填"
	}
	if req.DailyLimit == nil {
		fields["daily_limit"] = "必填"
	}
	if len(fields) > 0 {
		httpx.Fail(c, errs.Invalid(fields))
		return
	}
	next := service.ResellerSettings{Enabled: *req.Enabled, DiscountBP: *req.DiscountBP, DailyLimit: *req.DailyLimit}
	if req.GiftCardPrefix != nil {
		next.GiftCardPrefix = *req.GiftCardPrefix
	} else {
		cur, err := h.svc.ResellerSettings(ctx)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		next.GiftCardPrefix = cur.GiftCardPrefix
	}
	if err := h.svc.SetResellerSettings(ctx, next); err != nil {
		httpx.Fail(c, err)
		return
	}
	v, err := h.svc.ResellerSettings(ctx)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, toResellerSettingsResponse(v))
}
