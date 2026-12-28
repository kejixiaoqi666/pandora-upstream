package handler

// 分销商分站（00262）的路由。金额一律整数分。
//   - 分销中心（登录）：GET、PUT /me/reseller/storefront，GET /me/reseller/storefront/orders。
//   - 客户（免登录，分销专用订阅域名或已核实的店铺域名）：GET /shop/… 的数据接口、下单、付款、查单。
//     按来源 IP 与网段严格限频（同兑换页的做法）；下单不挂幂等（幂等认领要登录主体）：重复提交只多一张待付单，到期自动作废，不动钱。

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/module/reseller/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/domainrole"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// StorefrontService 是分站用到的 service 方法。
type StorefrontService interface {
	MyStorefront(ctx context.Context) (service.StorefrontView, error)
	SaveStorefront(ctx context.Context, in service.StorefrontSave) (service.StorefrontView, error)
	MyStorefrontOrders(ctx context.Context, limit int) ([]ordersvc.ShopOrder, error)
	ShopPage(ctx context.Context, code string) (service.ShopPage, error)
	ShopRenewLookup(ctx context.Context, code, link string) (service.ShopRenewal, error)
	ShopPlace(ctx context.Context, code string, priceID uuid.UUID, link string, origin ordersvc.RequestOrigin) (service.ShopPlaced, error)
	ShopPay(ctx context.Context, code string, orderID uuid.UUID, token, provider, method string) (paymentsvc.IntentResult, error)
	ShopOrderStatus(ctx context.Context, code string, orderID uuid.UUID, token string, refresh bool) (service.ShopOrderStatus, error)
}

const (
	// shopPerMinute、shopNetPer10Min 是分站接口每个来源 IP 每分钟、每个网段每 10 分钟的请求数（几个接口合计）。
	shopPerMinute   = 30
	shopNetPer10Min = 300
	// shopOrdersPerHour 是每个来源 IP 每小时最多下几张分站单。
	shopOrdersPerHour = 20
	// switchCheckout 是全站「下单与支付」停机开关（与 order handler 的 SwitchCheckout 同一个）：关着时分站也不建单、不发起支付，查单照常
	switchCheckout = "billing.checkout"
)

func (h *Handler) registerStorefront(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/me/reseller/storefront", k.RequireAuth, h.myStorefront)
	v1.PUT("/me/reseller/storefront", k.RequireAuth, h.limit(ratelimit.Dimension{Rule: ratelimit.PerWindow("reseller_storefront_save", 60, time.Hour), Key: byAccount}), h.saveStorefront)
	v1.GET("/me/reseller/storefront/orders", k.RequireAuth, h.myStorefrontOrders)

	shop := h.limit(
		ratelimit.Dimension{Rule: ratelimit.PerMinute("reseller_shop_ip", shopPerMinute).StrictMode(), Key: ratelimit.ByIP},
		ratelimit.Dimension{Rule: ratelimit.PerWindow("reseller_shop_net", shopNetPer10Min, 10*time.Minute).StrictMode(), Key: ratelimit.ByIPPrefix},
	)
	v1.GET("/shop", shop, h.shopPage)
	v1.POST("/shop/renew/lookup", shop, h.shopRenewLookup)
	checkout := k.Switch(switchCheckout)
	v1.POST("/shop/orders", shop, checkout,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerWindow("reseller_shop_order_ip", shopOrdersPerHour, time.Hour).StrictMode(), Key: ratelimit.ByIP}),
		h.shopPlace)
	v1.POST("/shop/orders/:id/pay", shop, checkout, h.shopPay)
	v1.POST("/shop/orders/:id", shop, h.shopOrder)
}

// ---- 分销中心 ----

type storefrontItemDTO struct {
	PlanID        string `json:"plan_id"`
	PlanName      string `json:"plan_name"`
	Kind          string `json:"kind"`
	PriceID       string `json:"price_id"`
	Interval      string `json:"interval"`
	IntervalCount int    `json:"interval_count"`
	ValidityDays  *int   `json:"validity_days"`
	ListAmount    int64  `json:"list_amount"`
	Cost          int64  `json:"cost"`
	Amount        *int64 `json:"amount"`
}

type storefrontResponse struct {
	Enabled bool                `json:"enabled"`
	Code    string              `json:"code"`
	Title   string              `json:"title"`
	URL     string              `json:"url"`
	Items   []storefrontItemDTO `json:"items"`
}

func storefrontReply(c *gin.Context, v service.StorefrontView, err error) {
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	out := storefrontResponse{Enabled: v.Enabled, Code: v.Code, Title: v.Title, URL: v.URL, Items: make([]storefrontItemDTO, 0, len(v.Items))}
	for _, it := range v.Items {
		d := storefrontItemDTO{
			PlanID: it.PlanID.String(), PlanName: it.PlanName, Kind: it.Kind, PriceID: it.PriceID.String(),
			Interval: it.Interval, IntervalCount: it.Count, ValidityDays: it.ValidityDays,
			ListAmount: cc.of(it.List), Cost: cc.of(it.Cost),
		}
		if it.Amount != nil {
			a := cc.of(*it.Amount)
			d.Amount = &a
		}
		out.Items = append(out.Items, d)
	}
	if cc.err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, cc.err))
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, out)
}

func (h *Handler) myStorefront(c *gin.Context) {
	v, err := h.svc.MyStorefront(c.Request.Context())
	storefrontReply(c, v, err)
}

type storefrontSaveRequest struct {
	Enabled bool   `json:"enabled"`
	Title   string `json:"title"`
	Prices  []struct {
		PriceID string `json:"price_id"`
		Amount  int64  `json:"amount"`
	} `json:"prices"`
}

func (h *Handler) saveStorefront(c *gin.Context) {
	var req storefrontSaveRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if len(req.Prices) > 500 {
		httpx.Fail(c, errs.Invalid(map[string]string{"prices": "最多 500 档"}))
		return
	}
	in := service.StorefrontSave{Enabled: req.Enabled, Title: req.Title, Prices: make([]service.StorefrontPriceInput, 0, len(req.Prices))}
	for _, p := range req.Prices {
		id, err := uuid.Parse(p.PriceID)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"prices": "价格档不对，请刷新页面"}))
			return
		}
		in.Prices = append(in.Prices, service.StorefrontPriceInput{PriceID: id, Amount: money.FromCents(p.Amount)})
	}
	v, err := h.svc.SaveStorefront(c.Request.Context(), in)
	storefrontReply(c, v, err)
}

type storefrontOrderDTO struct {
	OrderNo        string  `json:"order_no"`
	Kind           string  `json:"kind"`
	PlanName       string  `json:"plan_name"`
	Amount         int64   `json:"amount"`
	Profit         int64   `json:"profit"`
	Status         string  `json:"status"`
	CreatedAt      string  `json:"created_at"`
	PaidAt         *string `json:"paid_at"`
	SubscriptionID *string `json:"subscription_id"`
}

type storefrontOrdersResponse struct {
	Items []storefrontOrderDTO `json:"items"`
}

func (h *Handler) myStorefrontOrders(c *gin.Context) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))
	rows, err := h.svc.MyStorefrontOrders(c.Request.Context(), limit)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	out := make([]storefrontOrderDTO, 0, len(rows))
	for _, o := range rows {
		d := storefrontOrderDTO{
			OrderNo: o.OrderNo, Kind: o.Kind, PlanName: o.PlanName, Amount: cc.of(o.Amount), Profit: cc.of(o.Profit),
			Status: shopStatus(o.Status), CreatedAt: o.CreatedAt.UTC().Format(time.RFC3339), PaidAt: optTime(o.PaidAt),
		}
		if o.SubscriptionID != nil {
			s := o.SubscriptionID.String()
			d.SubscriptionID = &s
		}
		out = append(out, d)
	}
	if cc.err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, cc.err))
		return
	}
	httpx.OK(c, storefrontOrdersResponse{Items: out})
}

// shopStatus 把订单状态换成分站页面的叫法（待付叫 pending）。
func shopStatus(s string) string {
	if s == ordersvc.StatusPending {
		return "pending"
	}
	return s
}

// ---- 客户 ----

type shopPriceDTO struct {
	PriceID       string `json:"price_id"`
	Interval      string `json:"interval"`
	IntervalCount int    `json:"interval_count"`
	ValidityDays  *int   `json:"validity_days"`
	Amount        int64  `json:"amount"`
}

type shopPlanDTO struct {
	PlanID       string         `json:"plan_id"`
	Name         string         `json:"name"`
	Kind         string         `json:"kind"`
	TrafficBytes *int64         `json:"traffic_bytes"`
	DeviceLimit  *int           `json:"device_limit"`
	Prices       []shopPriceDTO `json:"prices"`
}

type shopPageResponse struct {
	Code          string        `json:"code"`
	Title         string        `json:"title"`
	Tagline       string        `json:"tagline"`
	Intro         string        `json:"intro"`
	TelegramURL   string        `json:"telegram_url"`
	TelegramLabel string        `json:"telegram_label"`
	Plans         []shopPlanDTO `json:"plans"`
}

func shopPrices(cc *cents, in []service.ShopPrice) []shopPriceDTO {
	out := make([]shopPriceDTO, 0, len(in))
	for _, p := range in {
		out = append(out, shopPriceDTO{
			PriceID: p.PriceID.String(), Interval: p.Interval, IntervalCount: p.Count, ValidityDays: p.ValidityDays, Amount: cc.of(p.Amount),
		})
	}
	return out
}

// shopReplyOK 写客户接口的成功响应：不缓存、不带来源。
func shopReplyOK(c *gin.Context, status int, cc cents, body any) {
	if cc.err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, cc.err))
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	if status == http.StatusCreated {
		httpx.Created(c, body)
		return
	}
	httpx.OK(c, body)
}

func (h *Handler) shopPage(c *gin.Context) {
	p, err := h.svc.ShopPage(c.Request.Context(), c.Query("s"))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	out := shopPageResponse{
		Code: p.Code, Title: p.Title, Tagline: p.Tagline, Intro: p.Intro,
		TelegramURL: p.TelegramURL, TelegramLabel: p.TelegramLabel, Plans: make([]shopPlanDTO, 0, len(p.Plans)),
	}
	for _, pl := range p.Plans {
		out.Plans = append(out.Plans, shopPlanDTO{
			PlanID: pl.PlanID.String(), Name: pl.Name, Kind: pl.Kind, TrafficBytes: pl.TrafficBytes, DeviceLimit: pl.DeviceLimit,
			Prices: shopPrices(&cc, pl.Prices),
		})
	}
	shopReplyOK(c, http.StatusOK, cc, out)
}

type shopLookupRequest struct {
	S    string `json:"s"`
	Link string `json:"link"`
}

func (h *Handler) shopRenewLookup(c *gin.Context) {
	var req shopLookupRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := h.svc.ShopRenewLookup(c.Request.Context(), req.S, req.Link)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	shopReplyOK(c, http.StatusOK, cc, struct {
		PlanName          string         `json:"plan_name"`
		ExpiresAt         *string        `json:"expires_at"`
		ActivationPending bool           `json:"activation_pending"`
		Renewable         bool           `json:"renewable"`
		Prices            []shopPriceDTO `json:"prices"`
	}{r.PlanName, optTime(r.ExpiresAt), r.ActivationPending, r.Renewable, shopPrices(&cc, r.Prices)})
}

type shopPlaceRequest struct {
	S       string `json:"s"`
	PriceID string `json:"price_id"`
	Link    string `json:"link"`
}

func (h *Handler) shopPlace(c *gin.Context) {
	var req shopPlaceRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	priceID, err := uuid.Parse(req.PriceID)
	if err != nil {
		httpx.Fail(c, ordersvc.ErrShopPriceBelowCost)
		return
	}
	origin := ordersvc.RequestOrigin{UserAgent: c.GetHeader("User-Agent"), Origin: c.GetHeader("Origin"), Referer: c.GetHeader("Referer")}
	p, err := h.svc.ShopPlace(c.Request.Context(), req.S, priceID, req.Link, origin)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	shopReplyOK(c, http.StatusCreated, cc, struct {
		OrderID   string `json:"order_id"`
		Token     string `json:"token"`
		OrderNo   string `json:"order_no"`
		Kind      string `json:"kind"`
		PlanName  string `json:"plan_name"`
		Amount    int64  `json:"amount"`
		ExpiresAt string `json:"expires_at"`
	}{p.Order.OrderID.String(), p.Token, p.Order.OrderNo, p.Order.Kind, p.Order.PlanName, cc.of(p.Order.Amount), p.Order.ExpiresAt.UTC().Format(time.RFC3339)})
}

type shopPayRequest struct {
	S        string `json:"s"`
	Token    string `json:"token"`
	Provider string `json:"provider"`
	Method   string `json:"method"`
}

type shopPayResponse struct {
	IntentID    string            `json:"intent_id"`
	HTTPMethod  string            `json:"http_method"`
	RedirectURL string            `json:"redirect_url"`
	FormFields  map[string]string `json:"form_fields"`
	Amount      int64             `json:"amount"`
	Surcharge   int64             `json:"surcharge"`
	Reused      bool              `json:"reused"`
	Display     *shopPayDisplay   `json:"display,omitempty"`
}

type shopPayDisplay struct {
	Address   string     `json:"address"`
	Amount    string     `json:"amount"`
	Token     string     `json:"token"`
	Network   string     `json:"network"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Expired   bool       `json:"expired"`
	QR        string     `json:"qr,omitempty"`
}

func (h *Handler) shopPay(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req shopPayRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := h.svc.ShopPay(c.Request.Context(), req.S, id, req.Token, req.Provider, req.Method)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	fields := r.FormFields
	if fields == nil {
		fields = map[string]string{}
	}
	out := shopPayResponse{
		IntentID: r.IntentID.String(), HTTPMethod: r.HTTPMethod, RedirectURL: r.RedirectURL, FormFields: fields,
		Amount: cc.of(r.Amount), Surcharge: cc.of(r.Surcharge), Reused: r.Reused,
	}
	if d := r.Display; d != nil {
		pd := shopPayDisplay{Address: d.Address, Amount: d.Amount, Token: d.Token, Network: d.Network, Expired: d.Expired, QR: r.DisplayQR}
		if !d.ExpiresAt.IsZero() {
			exp := d.ExpiresAt
			pd.ExpiresAt = &exp
		}
		out.Display = &pd
	}
	shopReplyOK(c, http.StatusCreated, cc, out)
}

type shopOrderRequest struct {
	S       string `json:"s"`
	Token   string `json:"token"`
	Refresh bool   `json:"refresh"`
}

type shopSubscriptionDTO struct {
	Link              string  `json:"link"`
	ImportURL         string  `json:"import_url"`
	ExpiresAt         *string `json:"expires_at"`
	ActivationPending bool    `json:"activation_pending"`
}

func (h *Handler) shopOrder(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req shopOrderRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	st, err := h.svc.ShopOrderStatus(c.Request.Context(), req.S, id, req.Token, req.Refresh)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	o := st.Order
	sub, err := shopSubscription(c, st.Subscription)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	shopReplyOK(c, http.StatusOK, cc, struct {
		OrderNo      string               `json:"order_no"`
		Kind         string               `json:"kind"`
		PlanName     string               `json:"plan_name"`
		Amount       int64                `json:"amount"`
		Status       string               `json:"status"`
		ExpiresAt    string               `json:"expires_at"`
		Subscription *shopSubscriptionDTO `json:"subscription"`
	}{o.OrderNo, o.Kind, o.PlanName, cc.of(o.Amount), shopStatus(o.Status), o.ExpiresAt.UTC().Format(time.RFC3339), sub})
}

// shopSubscription 是已开通的订阅：店铺域名上再发一个导入页短地址（10 分钟有效）。
func shopSubscription(c *gin.Context, v *subsvc.GiftCardView) (*shopSubscriptionDTO, error) {
	if v == nil {
		return nil, nil
	}
	out := &shopSubscriptionDTO{Link: v.Link, ActivationPending: v.State == "pending"}
	if !out.ActivationPending && !v.Permanent {
		out.ExpiresAt = optTime(&v.PeriodEnd)
	}
	if shop, ok := domainrole.CurrentShop(c); ok && v.Link != "" {
		u, err := shop.IssueImport(c, v.Link)
		if err != nil {
			return nil, err
		}
		out.ImportURL = u
	}
	return out, nil
}
