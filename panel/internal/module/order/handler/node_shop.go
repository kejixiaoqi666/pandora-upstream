package handler

// 用户端的独立节点商品列表（2026-11-12 从 node 迁来，路径与 JSON 不变）：只给用户该看的——名称、说明、在售价格、
// 自己当前的持有情况；不回节点名与地址。买是 POST /me/node-orders，我的独立节点与改放在 subscription 模块。

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

type nodeShopPriceResponse struct {
	ID            string `json:"id"`
	Interval      string `json:"interval"`
	IntervalCount int    `json:"interval_count"`
	Amount        int64  `json:"amount"`
}

type nodeShopItemResponse struct {
	ID          string                  `json:"id"`
	Name        string                  `json:"name"`
	Description string                  `json:"description"`
	Prices      []nodeShopPriceResponse `json:"prices"`
	// Held 为真表示此刻持有；HeldUntil 为空且 Held 为真是长期有效（后台赠的）
	Held      bool       `json:"held"`
	HeldUntil *time.Time `json:"held_until"`
	CanBuy    bool       `json:"can_buy"`
	CanRenew  bool       `json:"can_renew"`
	// BoundSubscriptionID 是持有时节点放在哪一份；BindTargets 是新买时能放进的那几份（第一份是缺省）
	BoundSubscriptionID *string  `json:"bound_subscription_id"`
	BindTargets         []string `json:"bind_targets"`
	// TrafficBytes 是每月流量（字节），按购买日每月清零；null = 不限
	TrafficBytes *int64 `json:"traffic_bytes"`
}

type nodeShopResponse struct {
	Items []nodeShopItemResponse `json:"items"`
}

func idString(id *uuid.UUID) *string {
	if id == nil {
		return nil
	}
	s := id.String()
	return &s
}

func idStrings(ids []uuid.UUID) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = id.String()
	}
	return out
}

// nodeShop 用户端商品列表：在售、买家有资格的商品与他的持有情况。
func (h *Handler) nodeShop(c *gin.Context) {
	list, err := h.svc.NodeShop(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := nodeShopResponse{Items: make([]nodeShopItemResponse, 0, len(list))}
	for _, it := range list {
		row := nodeShopItemResponse{
			ID: it.ID.String(), Name: it.Name, Description: it.Description, Prices: make([]nodeShopPriceResponse, len(it.Prices)),
			Held: it.Held, HeldUntil: it.HeldUntil,
			// 能不能买：没持有看新购开关；持有且有到期日看续费开关；长期有效的不用买
			CanBuy:              !it.Held && it.AllowNew,
			CanRenew:            it.Held && it.HeldUntil != nil && it.AllowRenewal,
			BoundSubscriptionID: idString(it.BoundSubscription),
			BindTargets:         idStrings(it.BindTargets),
			TrafficBytes:        it.TrafficBytes,
		}
		for i, pr := range it.Prices {
			cents, err := money.ToCents(pr.Amount)
			if err != nil {
				httpx.Fail(c, errs.Wrap(errs.Internal, err))
				return
			}
			row.Prices[i] = nodeShopPriceResponse{ID: pr.ID.String(), Interval: pr.Interval, IntervalCount: pr.IntervalCount, Amount: cents}
		}
		out.Items = append(out.Items, row)
	}
	httpx.OK(c, out)
}
