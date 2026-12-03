package handler

import (
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
)

// 迁入的旧系统历史订单（V-79，只读留档）：用户端 GET /legacy-orders（本人）、后台 GET /legacy-orders（可按订单号或邮箱搜）。

type legacyOrderResponse struct {
	ID               string     `json:"id"`
	TradeNo          string     `json:"trade_no"`
	Kind             string     `json:"kind"`
	Status           string     `json:"status"`
	PlanName         *string    `json:"plan_name"`
	Period           string     `json:"period"`
	TotalAmount      int64      `json:"total_amount"`
	DiscountAmount   int64      `json:"discount_amount"`
	HandlingAmount   int64      `json:"handling_amount"`
	BalanceAmount    int64      `json:"balance_amount"`
	PaymentName      *string    `json:"payment_name"`
	CommissionAmount int64      `json:"commission_amount"`
	CreatedAt        time.Time  `json:"created_at"`
	PaidAt           *time.Time `json:"paid_at"`
}

type myLegacyOrdersResponse struct {
	Orders []legacyOrderResponse `json:"orders"`
	Total  int64                 `json:"total"`
}

type adminLegacyOrderRowResponse struct {
	legacyOrderResponse
	UserID    string `json:"user_id"`
	UserEmail string `json:"user_email"`
}

type adminLegacyOrdersResponse struct {
	Orders []adminLegacyOrderRowResponse `json:"orders"`
	Total  int64                         `json:"total"`
}

func legacyOrderFrom(cc *cents, v service.LegacyOrderView) legacyOrderResponse {
	return legacyOrderResponse{
		ID: v.ID.String(), TradeNo: v.TradeNo, Kind: v.Kind, Status: v.Status, PlanName: v.PlanName, Period: v.Period,
		TotalAmount: cc.of(v.TotalAmount), DiscountAmount: cc.of(v.DiscountAmount), HandlingAmount: cc.of(v.HandlingAmount),
		BalanceAmount: cc.of(v.BalanceAmount), PaymentName: v.PaymentName, CommissionAmount: cc.of(v.CommissionAmount),
		CreatedAt: v.CreatedAt, PaidAt: v.PaidAt,
	}
}

func legacyFilter(c *gin.Context, defaultLimit int) (service.LegacyFilter, error) {
	limit, offset, err := pagination.Parse(c, defaultLimit, listMax)
	if err != nil {
		return service.LegacyFilter{}, err
	}
	f := service.LegacyFilter{
		Statuses: splitStatuses(c.Query("status")),
		Kinds:    splitStatuses(c.Query("kind")),
		Q:        strings.TrimSpace(c.Query("q")),
		Limit:    limit,
		Offset:   offset,
	}
	return f, rejectNUL(map[string]string{"q": f.Q, "status": c.Query("status"), "kind": c.Query("kind")})
}

// myLegacyOrders 用户端「迁移前的订单」。
func (h *Handler) myLegacyOrders(c *gin.Context) {
	f, err := legacyFilter(c, customerListDefault)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	f.Q = "" // 用户端只看自己的订单，不收搜索词
	res, err := h.svc.MyLegacyOrders(c.Request.Context(), f)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	out := myLegacyOrdersResponse{Orders: make([]legacyOrderResponse, 0, len(res.Orders)), Total: res.Total}
	for _, v := range res.Orders {
		out.Orders = append(out.Orders, legacyOrderFrom(&cc, v))
	}
	if cc.err != nil {
		httpx.Fail(c, cc.err)
		return
	}
	httpx.OK(c, out)
}

// adminLegacyOrders 后台历史订单列表；user_id 可选（用户详情「历史订单」页签），格式不对与订单列表同样回 422 fields.user_id。
func (h *Handler) adminLegacyOrders(c *gin.Context) {
	f, err := legacyFilter(c, adminListDefault)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if raw := strings.TrimSpace(c.Query("user_id")); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"user_id": "格式不正确"}))
			return
		}
		f.UserID = &id
	}
	res, err := h.svc.AdminLegacyOrders(c.Request.Context(), f)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	out := adminLegacyOrdersResponse{Orders: make([]adminLegacyOrderRowResponse, 0, len(res.Orders)), Total: res.Total}
	for _, v := range res.Orders {
		out.Orders = append(out.Orders, adminLegacyOrderRowResponse{
			legacyOrderResponse: legacyOrderFrom(&cc, v), UserID: v.UserID.String(), UserEmail: v.UserEmail,
		})
	}
	if cc.err != nil {
		httpx.Fail(c, cc.err)
		return
	}
	httpx.OK(c, out)
}
