package handler

import (
	"github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/shopspring/decimal"
)

// customerPrice 是用户端展示的一档在售价；unit_amount 是整数分。
type customerPrice struct {
	ID              string `json:"id"`
	BillingInterval string `json:"billing_interval"`
	IntervalCount   int    `json:"interval_count"`
	UnitAmount      int64  `json:"unit_amount"`
	ValidityDays    *int   `json:"validity_days"`
}

// customerReset 是用户端展示的流量重置价；整个 reset 在套餐没开重置时为 null。
type customerReset struct {
	Price int64 `json:"price"`
	Limit *int  `json:"limit"`
}

// customerPlan 是用户端目录里的一项：当前发布版本的用量与这次能用的价格。
type customerPlan struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
	Kind        string  `json:"kind"`
	// TrafficReset 是 cycle 或 month：流量按计费周期还是每月重置，用户端据此写「每周期」还是「每月」。
	TrafficReset string `json:"traffic_reset"`
	Recommended  bool   `json:"recommended"`
	// AllowNewPurchase 为假：不接新购（另买一份、一次性叠加），已持有的照 AllowRenewal 续；用户端选购页据此不列
	AllowNewPurchase bool            `json:"allow_new_purchase"`
	AllowRenewal     bool            `json:"allow_renewal"`
	TrafficBytes     *int64          `json:"traffic_bytes"`
	MaxDevices       *int            `json:"max_devices"`
	ThrottleKbps     *int            `json:"throttle_kbps"`
	Prices           []customerPrice `json:"prices"`
	Reset            *customerReset  `json:"reset"`
}

type customerPlansResponse struct {
	Plans []customerPlan `json:"plans"`
}

// customerPlanFrom 组装用户端目录里的一项。
func customerPlanFrom(op service.OfferPlan) customerPlan {
	prices := make([]customerPrice, len(op.Prices))
	for i, p := range op.Prices {
		prices[i] = customerPrice{
			ID:              p.ID.String(),
			BillingInterval: p.BillingInterval,
			IntervalCount:   p.IntervalCount,
			UnitAmount:      money.MustCents(p.UnitAmount),
			ValidityDays:    p.ValidityDays,
		}
	}
	return customerPlan{
		ID:               op.Plan.ID.String(),
		Name:             op.Plan.Name,
		Description:      op.Plan.Description,
		Kind:             op.Plan.Kind,
		TrafficReset:     op.Plan.TrafficReset,
		Recommended:      op.Plan.Recommended,
		AllowNewPurchase: op.Plan.AllowNewPurchase,
		AllowRenewal:     op.Plan.AllowRenewal,
		TrafficBytes:     op.Version.TrafficLimit(),
		MaxDevices:       op.Version.MaxDevices,
		ThrottleKbps:     op.Version.ThrottleKbps,
		Prices:           prices,
		Reset:            customerResetFrom(op.Plan.ResetPrice, op.Plan.ResetLimit),
	}
}

// customerResetFrom 把套餐的流量重置价格与次数上限转成响应；没开重置（价格为 nil）时整个 reset 为 null。
func customerResetFrom(price *decimal.Decimal, limit *int) *customerReset {
	if price == nil {
		return nil
	}
	return &customerReset{Price: money.MustCents(*price), Limit: limit}
}

func customerPlansFrom(offers []service.OfferPlan) []customerPlan {
	out := make([]customerPlan, len(offers))
	for i, op := range offers {
		out[i] = customerPlanFrom(op)
	}
	return out
}
