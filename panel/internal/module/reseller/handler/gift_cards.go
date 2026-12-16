package handler

// 分销礼品卡的路由（功能来源 PR #228，规则见 .agents/rules/module-reseller-gift.md）。
//
//   - 分销中心（要登录）：开卡挂幂等（动钱）；取卡密不挂幂等（响应里有完整卡密，不能录进幂等表；重取本身无害）；
//     退款挂幂等（动钱，录下的响应只有张数与金额）。
//   - 公共兑换（免登录，在分销专用订阅域名上）：GET /redeem 是自包含的兑换页；POST /v1/redeem… 按来源 IP 与网段限频，
//     Redis 故障时拒绝（StrictMode）。响应里有链接与管理编号，一律不进幂等表；网络重试由 service 认同一卡密 + 同一密码。

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/module/reseller/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/domainrole"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// 礼品卡的幂等作用域。
const (
	ScopeGiftOpen   = "reseller_gift_open"
	ScopeGiftRefund = "reseller_gift_refund"
)

const (
	// revealPerMinute 是每个账号每分钟取几次卡密（一次最多 200 张）。
	revealPerMinute = 30
	// redeemPerMinute、redeemNetPer10Min 是兑换页每个来源 IP 每分钟、每个网段每 10 分钟的请求数（三个接口合计）。
	redeemPerMinute   = 20
	redeemNetPer10Min = 200
)

// GiftService 是礼品卡路由用到的 reseller service 方法；*service.Service 实现它。
type GiftService interface {
	OpenGiftCards(ctx context.Context, in service.GiftOpenInput, reply func(service.GiftOpened) (idemsvc.Response, error)) (service.GiftOpened, error)
	RevealGiftCards(ctx context.Context, ids []uuid.UUID) ([]service.RevealedCard, error)
	RefundGiftCards(ctx context.Context, ids []uuid.UUID, reply func(service.GiftRefunded) (idemsvc.Response, error)) (service.GiftRefunded, error)
	GiftCards(ctx context.Context, q service.GiftCardQuery) (service.GiftCardPage, error)
	GiftBatches(ctx context.Context, limit, offset int) ([]service.GiftBatch, int, error)
	SetIntro(ctx context.Context, tagline, intro string) error
	PreviewGiftCard(ctx context.Context, code string) (service.GiftPreview, error)
	RedeemGiftCard(ctx context.Context, code, secret, retryToken string) (service.GiftHolding, error)
	GiftSubscriptionID(ctx context.Context, code string) (uuid.UUID, error)
	ShopRedeemURL(context.Context, uuid.UUID) (string, error)
	GiftHolder(ctx context.Context, holderID, secret string) (service.GiftHolding, error)
	GiftHolderRotate(ctx context.Context, holderID, secret string) (service.GiftHolding, error)
}

var (
	_ GiftService      = (*service.Service)(nil)
	_ route.RootModule = (*Handler)(nil)
)

// registerGiftPublic 挂分销中心的礼品卡路由与公共兑换接口（RegisterPublic 调）。
func (h *Handler) registerGiftPublic(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/me/reseller/gift-cards", k.RequireAuth, h.giftCards)
	v1.POST("/me/reseller/gift-cards/lookup", k.RequireAuth,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("reseller_gift_lookup", revealPerMinute), Key: byAccount}), h.giftLookup)
	v1.GET("/me/reseller/gift-card-batches", k.RequireAuth, h.giftBatches)
	v1.POST("/me/reseller/gift-cards/open", k.RequireAuth, k.Idempotency(ScopeGiftOpen), h.giftOpen)
	v1.POST("/me/reseller/gift-cards/reveal", k.RequireAuth,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerMinute("reseller_gift_reveal", revealPerMinute), Key: byAccount}), h.giftReveal)
	v1.POST("/me/reseller/gift-cards/refund", k.RequireAuth, k.Idempotency(ScopeGiftRefund), h.giftRefund)
	v1.POST("/me/reseller/intro", k.RequireAuth, h.setIntro)

	redeem := h.limit(
		ratelimit.Dimension{Rule: ratelimit.PerMinute("reseller_redeem_ip", redeemPerMinute).StrictMode(), Key: ratelimit.ByIP},
		ratelimit.Dimension{Rule: ratelimit.PerWindow("reseller_redeem_net", redeemNetPer10Min, 10*time.Minute).StrictMode(), Key: ratelimit.ByIPPrefix},
	)
	v1.POST("/redeem/preview", redeem, h.preview)
	v1.POST("/redeem", redeem, h.redeem)
	v1.POST("/redeem/holder", redeem, h.holder)
	v1.POST("/redeem/holder/rotate", redeem, h.holderRotate)
}

// ---- 分销中心 ----

type giftCardDTO struct {
	ShopManaged    bool       `json:"shop_managed"`
	SubscriptionID *uuid.UUID `json:"subscription_id,omitempty"`
	PayOnRedeem    bool       `json:"pay_on_redeem"`
	ID             string     `json:"id"`
	PlanID         string     `json:"plan_id"`
	PlanName       string     `json:"plan_name"`
	// Tail 是卡密末尾 4 位（列表里只有它，没有完整卡密）
	Tail string `json:"tail"`
	// Status：stock（没取出过，可退款）、revealed（取出过，未兑换）、redeemed、voided（已退款）
	Status     string  `json:"status"`
	CreatedAt  string  `json:"created_at"`
	RevealedAt *string `json:"revealed_at"`
	RedeemedAt *string `json:"redeemed_at"`
	VoidedAt   *string `json:"voided_at"`
	// UnitPrice 是开卡时这张的实付（整数分；退款原数退回）
	UnitPrice int64 `json:"unit_price"`
}

type giftCardsResponse struct {
	PlatformRedeemURL string         `json:"platform_redeem_url"`
	Items             []giftCardDTO  `json:"items"`
	Total             int            `json:"total"`
	Counts            map[string]int `json:"counts"`
	// Prefix 是当前的卡密前缀（后台设置；只是显示）
	Prefix string `json:"prefix"`
	// RedeemURL 是公共兑换页地址；分销专用域名没配时为空串
	RedeemURL string `json:"redeem_url"`
}

func optTime(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func (h *Handler) giftCards(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, 50, service.GiftCardPageMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	page, err := h.svc.GiftCards(c.Request.Context(), service.GiftCardQuery{Status: c.Query("status"), Tail: c.Query("tail"), Limit: limit, Offset: offset})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	out := giftCardsResponse{Items: make([]giftCardDTO, 0, len(page.Items)), Total: page.Total, Counts: page.Counts, Prefix: page.Prefix, RedeemURL: page.RedeemURL}
	out.PlatformRedeemURL = page.RedeemURL
	p, _ := authn.FromGin(c)
	custom, err := h.svc.ShopRedeemURL(c.Request.Context(), p.UserID)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if custom != "" {
		out.RedeemURL = custom
	}
	for _, it := range page.Items {
		out.Items = append(out.Items, giftCardDTO{
			ShopManaged: it.ShopManaged, SubscriptionID: it.SubscriptionID,
			UnitPrice: cc.of(it.UnitPrice), PayOnRedeem: it.PayOnRedeem,
			ID: it.ID.String(), PlanID: it.PlanID.String(), PlanName: it.PlanName, Tail: it.Tail, Status: it.Status,
			CreatedAt: it.CreatedAt.UTC().Format(time.RFC3339), RevealedAt: optTime(it.RevealedAt), RedeemedAt: optTime(it.RedeemedAt), VoidedAt: optTime(it.VoidedAt),
		})
	}
	if cc.err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, cc.err))
		return
	}
	httpx.OK(c, out)
}

type giftBatchDTO struct {
	PayOnRedeem bool   `json:"pay_on_redeem"`
	ID          string `json:"id"`
	PlanID      string `json:"plan_id"`
	PlanName    string `json:"plan_name"`
	Count       int    `json:"count"`
	UnitPrice   int64  `json:"unit_price"`
	Total       int64  `json:"total"`
	CreatedAt   string `json:"created_at"`
	Stock       int    `json:"stock"`
	Revealed    int    `json:"revealed"`
	Redeemed    int    `json:"redeemed"`
	Voided      int    `json:"voided"`
}

func (h *Handler) giftBatches(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, 20, service.GiftCardPageMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, err := h.svc.GiftBatches(c.Request.Context(), limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	items := make([]giftBatchDTO, 0, len(rows))
	for _, b := range rows {
		items = append(items, giftBatchDTO{
			ID: b.ID.String(), PlanID: b.PlanID.String(), PlanName: b.PlanName, Count: b.Count, UnitPrice: cc.of(b.UnitPrice), Total: cc.of(b.Total), PayOnRedeem: b.PayOnRedeem,
			CreatedAt: b.CreatedAt.UTC().Format(time.RFC3339), Stock: b.Stock, Revealed: b.Revealed, Redeemed: b.Redeemed, Voided: b.Voided,
		})
	}
	if cc.err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, cc.err))
		return
	}
	httpx.OK(c, giftBatchesResponse{Items: items, Total: total})
}

type giftBatchesResponse struct {
	Items []giftBatchDTO `json:"items"`
	Total int            `json:"total"`
}

type giftOpenRequest struct {
	PayOnRedeem bool      `json:"pay_on_redeem"`
	PlanID      uuid.UUID `json:"plan_id"`
	PriceID     uuid.UUID `json:"price_id"`
	Count       int       `json:"count"`
}

type giftOpenedResponse struct {
	BatchID   string `json:"batch_id"`
	Count     int    `json:"count"`
	UnitPrice int64  `json:"unit_price"`
	Total     int64  `json:"total"`
}

func giftOpenedFrom(o service.GiftOpened) (giftOpenedResponse, error) {
	unit, err := money.ToCents(o.UnitPrice)
	if err != nil {
		return giftOpenedResponse{}, err
	}
	total, err := money.ToCents(o.Total)
	if err != nil {
		return giftOpenedResponse{}, err
	}
	return giftOpenedResponse{BatchID: o.BatchID.String(), Count: o.Count, UnitPrice: unit, Total: total}, nil
}

func giftOpenedReply(o service.GiftOpened) (idemsvc.Response, error) {
	out, err := giftOpenedFrom(o)
	if err != nil {
		return idemsvc.Response{}, err
	}
	return idemsvc.JSON(http.StatusCreated, out)
}

func (h *Handler) giftOpen(c *gin.Context) {
	var req giftOpenRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if req.PlanID == uuid.Nil || req.PriceID == uuid.Nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"price_id": "请选择套餐与时长"}))
		return
	}
	if !req.PayOnRedeem {
		httpx.Fail(c, errs.Newf(errs.Conflict, "礼品卡已改为兑换时扣款，请刷新页面后再生成"))
		return
	}
	got, err := h.svc.OpenGiftCards(c.Request.Context(), service.GiftOpenInput{PlanID: req.PlanID, PriceID: req.PriceID, Count: req.Count}, giftOpenedReply)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out, err := giftOpenedFrom(got)
	if err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, err))
		return
	}
	httpx.Created(c, out)
}

type giftIDsRequest struct {
	IDs []uuid.UUID `json:"ids"`
}

func (h *Handler) giftReveal(c *gin.Context) {
	var req giftIDsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	cards, err := h.svc.RevealGiftCards(c.Request.Context(), req.IDs)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := giftRevealedResponse{Cards: make([]revealedCardDTO, 0, len(cards))}
	for _, x := range cards {
		out.Cards = append(out.Cards, revealedCardDTO{ID: x.ID.String(), Code: x.Code})
	}
	// 完整卡密等价现金：不让任何一层缓存
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, out)
}

type revealedCardDTO struct {
	ID   string `json:"id"`
	Code string `json:"code"`
}

type giftRevealedResponse struct {
	Cards []revealedCardDTO `json:"cards"`
}

type giftRefundedResponse struct {
	Count int   `json:"count"`
	Total int64 `json:"total"`
}

func giftRefundedFrom(r service.GiftRefunded) (giftRefundedResponse, error) {
	n, err := money.ToCents(r.Total)
	if err != nil {
		return giftRefundedResponse{}, err
	}
	return giftRefundedResponse{Count: r.Count, Total: n}, nil
}

func giftRefundedReply(r service.GiftRefunded) (idemsvc.Response, error) {
	out, err := giftRefundedFrom(r)
	if err != nil {
		return idemsvc.Response{}, err
	}
	return idemsvc.JSON(http.StatusOK, out)
}

func (h *Handler) giftRefund(c *gin.Context) {
	var req giftIDsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	got, err := h.svc.RefundGiftCards(c.Request.Context(), req.IDs, giftRefundedReply)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out, err := giftRefundedFrom(got)
	if err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, err))
		return
	}
	httpx.OK(c, out)
}

type introRequest struct {
	Tagline string `json:"tagline"`
	Intro   string `json:"intro"`
}

func (h *Handler) setIntro(c *gin.Context) {
	var req introRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.SetIntro(c.Request.Context(), req.Tagline, req.Intro); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type giftLookupResponse struct {
	SubscriptionID uuid.UUID `json:"subscription_id"`
}

func (h *Handler) giftLookup(c *gin.Context) {
	var req struct {
		Code string `json:"code"`
	}
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	id, err := h.svc.GiftSubscriptionID(c.Request.Context(), req.Code)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, giftLookupResponse{SubscriptionID: id})
}

// ---- 公共兑换 ----

type redeemRequest struct {
	RetryToken string `json:"retry_token"`
	Code       string `json:"code"`
	Password   string `json:"password"`
}

type holderRequest struct {
	HolderID string `json:"holder_id"`
	Password string `json:"password"`
}

// holdingResponse 是客户手里的那一份。state：pending（还没开始计时）、live、expired、ended。
type holdingResponse struct {
	ImportURL    string  `json:"import_url"`
	HolderID     string  `json:"holder_id,omitempty"`
	PlanName     string  `json:"plan_name"`
	State        string  `json:"state"`
	PeriodEnd    *string `json:"period_end"`
	Permanent    bool    `json:"permanent"`
	TrafficLimit *int64  `json:"traffic_limit"`
	TrafficUsed  int64   `json:"traffic_used"`
	Link         string  `json:"link"`
}

func writeHolding(c *gin.Context, g service.GiftHolding, err error) {
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	v := g.View
	out := holdingResponse{
		HolderID: g.HolderID, PlanName: v.PlanName, State: v.State, Permanent: v.Permanent,
		TrafficLimit: v.TrafficLimit, TrafficUsed: v.TrafficUsed, Link: v.Link,
	}
	if shop, ok := domainrole.CurrentShop(c); ok && g.ShopManaged {
		out.ImportURL, err = shop.IssueImport(c, v.Link)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	// 待激活的到期时刻还没定（第一次拉取才开始计时），永久的没有到期
	if v.State != "pending" && !v.Permanent {
		out.PeriodEnd = optTime(&v.PeriodEnd)
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, out)
}

type previewResponse struct {
	ShopManaged  bool   `json:"shop_managed"`
	PlanName     string `json:"plan_name"`
	Permanent    bool   `json:"permanent"`
	TrafficLimit *int64 `json:"traffic_limit"`
	// Redeemed 为真：这张卡已经兑换过，输当时设的管理密码取回链接与管理编号
	Redeemed bool `json:"redeemed"`
}

func (h *Handler) preview(c *gin.Context) {
	var req redeemRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	p, err := h.svc.PreviewGiftCard(c.Request.Context(), req.Code)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, previewResponse{ShopManaged: p.ShopManaged, PlanName: p.PlanName, Permanent: p.Permanent, TrafficLimit: p.TrafficLimit, Redeemed: p.Redeemed})
}

func (h *Handler) redeem(c *gin.Context) {
	var req redeemRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.RedeemGiftCard(c.Request.Context(), req.Code, req.Password, req.RetryToken)
	writeHolding(c, g, err)
}

func (h *Handler) holder(c *gin.Context) {
	var req holderRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.GiftHolder(c.Request.Context(), req.HolderID, req.Password)
	writeHolding(c, g, err)
}

func (h *Handler) holderRotate(c *gin.Context) {
	var req holderRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.GiftHolderRotate(c.Request.Context(), req.HolderID, req.Password)
	writeHolding(c, g, err)
}
