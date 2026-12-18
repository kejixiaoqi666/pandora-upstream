package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// createBoostOrderRequest 是 POST /me/subscriptions/:id/boost：买哪一档（流量字节数）加上结账部分。
type createBoostOrderRequest struct {
	BoostBytes int64 `json:"boost_bytes"`
	checkoutReq
}

// createBoostOrder 用户端买流量加油包：哪一份由路径给出；金额与 as_of、expect 来自 action=boost 的报价。
func (h *Handler) createBoostOrder(c *gin.Context) {
	subID, ok := pathID(c)
	if !ok {
		return
	}
	var req createBoostOrderRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if req.BoostBytes <= 0 {
		httpx.Fail(c, errs.Invalid(map[string]string{"boost_bytes": "必填，选一档"}))
		return
	}
	created, err := h.svc.CreateBoostOrder(c.Request.Context(), service.BoostOrderInput{
		SubscriptionID: subID,
		BoostBytes:     req.BoostBytes,
		Checkout:       req.checkout(requestOrigin(c)),
		Reply:          createdReply,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	writeCreated(c, created)
}
