package handler

// 分销礼品卡的路由（功能来源 PR #228，规则见 .agents/rules/module-reseller-gift.md）。
//
//   - 分销中心（要登录）：开卡挂幂等（动钱）；取卡密不挂幂等（响应里有完整卡密，不能录进幂等表；重取本身无害）；
//     退款挂幂等（动钱，录下的响应只有张数与金额）。
//   - 公共兑换（免登录，在分销专用订阅域名上）：GET /redeem 是自包含的兑换页；POST /v1/redeem… 按来源 IP 与网段限频，
//     Redis 故障时拒绝（StrictMode）。响应里有链接与管理编号，一律不进幂等表；网络重试由 service 认同一卡密 + 同一密码。

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/module/reseller/service"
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
	RedeemGiftCard(ctx context.Context, code, secret string) (service.GiftHolding, error)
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
	ID       string `json:"id"`
	PlanID   string `json:"plan_id"`
	PlanName string `json:"plan_name"`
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
	Items  []giftCardDTO  `json:"items"`
	Total  int            `json:"total"`
	Counts map[string]int `json:"counts"`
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
	for _, it := range page.Items {
		out.Items = append(out.Items, giftCardDTO{
			UnitPrice: cc.of(it.UnitPrice),
			ID:        it.ID.String(), PlanID: it.PlanID.String(), PlanName: it.PlanName, Tail: it.Tail, Status: it.Status,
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
	ID        string `json:"id"`
	PlanID    string `json:"plan_id"`
	PlanName  string `json:"plan_name"`
	Count     int    `json:"count"`
	UnitPrice int64  `json:"unit_price"`
	Total     int64  `json:"total"`
	CreatedAt string `json:"created_at"`
	Stock     int    `json:"stock"`
	Revealed  int    `json:"revealed"`
	Redeemed  int    `json:"redeemed"`
	Voided    int    `json:"voided"`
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
			ID: b.ID.String(), PlanID: b.PlanID.String(), PlanName: b.PlanName, Count: b.Count, UnitPrice: cc.of(b.UnitPrice), Total: cc.of(b.Total),
			CreatedAt: b.CreatedAt.UTC().Format(time.RFC3339), Stock: b.Stock, Revealed: b.Revealed, Redeemed: b.Redeemed, Voided: b.Voided,
		})
	}
	if cc.err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, cc.err))
		return
	}
	httpx.OK(c, gin.H{"items": items, "total": total})
}

type giftOpenRequest struct {
	PlanID  uuid.UUID `json:"plan_id"`
	PriceID uuid.UUID `json:"price_id"`
	Count   int       `json:"count"`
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
	type card struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	out := make([]card, 0, len(cards))
	for _, x := range cards {
		out = append(out, card{ID: x.ID.String(), Code: x.Code})
	}
	// 完整卡密等价现金：不让任何一层缓存
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, gin.H{"cards": out})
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

// ---- 公共兑换 ----

type redeemRequest struct {
	Code     string `json:"code"`
	Password string `json:"password"`
}

type holderRequest struct {
	HolderID string `json:"holder_id"`
	Password string `json:"password"`
}

// holdingResponse 是客户手里的那一份。state：pending（还没开始计时）、live、expired、ended。
type holdingResponse struct {
	HolderID     string  `json:"holder_id"`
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
	// 待激活的到期时刻还没定（第一次拉取才开始计时），永久的没有到期
	if v.State != "pending" && !v.Permanent {
		out.PeriodEnd = optTime(&v.PeriodEnd)
	}
	c.Header("Cache-Control", "no-store")
	httpx.OK(c, out)
}

type previewResponse struct {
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
	httpx.OK(c, previewResponse{PlanName: p.PlanName, Permanent: p.Permanent, TrafficLimit: p.TrafficLimit, Redeemed: p.Redeemed})
}

func (h *Handler) redeem(c *gin.Context) {
	var req redeemRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	g, err := h.svc.RedeemGiftCard(c.Request.Context(), req.Code, req.Password)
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

// ---- 兑换页 ----

// 兑换页是前端构建出的单个 HTML（panel/frontend/src/redeem，vite --mode redeem），脚本与样式都内联：
// 它在分销专用订阅域名上下发，那里 nginx 只放行订阅相关路径，引不到 /assets/。这里只把 __NONCE__ 换成本次请求的随机 nonce。
const redeemNonceMark = "__NONCE__"

// UseRedeemPage 接上前端构建出的兑换页（嵌在用户端产物里的 redeem.html）。没构建（仓库里的占位产物）或形状不对时
// 不接、返回原因，GET /redeem 回 404；不挡启动。
func (h *Handler) UseRedeemPage(shell []byte) error {
	s := string(shell)
	if !strings.Contains(s, redeemNonceMark) {
		return errors.New("兑换页模板缺少 nonce 占位")
	}
	if strings.Contains(s, ` src="./`) || strings.Contains(s, ` href="./`) {
		return errors.New("兑换页模板引用了外部文件")
	}
	h.redeemShell = shell
	return nil
}

// RegisterRoot 挂公共兑换页 GET /redeem（不在 /v1 下：客户手里的地址短、好念）。
func (h *Handler) RegisterRoot(r gin.IRoutes) {
	r.GET("/redeem", h.redeemPage)
}

// redeemPageCSP 只放行带 nonce 的内联脚本与样式、data: 图片，接口只连同源。
func redeemPageCSP(nonce string) string {
	return "default-src 'none'; img-src data:; style-src 'nonce-" + nonce + "'; script-src 'nonce-" + nonce +
		"'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}

func (h *Handler) redeemPage(c *gin.Context) {
	if h.redeemShell == nil {
		c.Status(http.StatusNotFound)
		return
	}
	b := make([]byte, 18)
	if _, err := rand.Read(b); err != nil {
		c.Status(http.StatusInternalServerError)
		return
	}
	nonce := base64.RawURLEncoding.EncodeToString(b)
	c.Header("Content-Security-Policy", redeemPageCSP(nonce))
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(strings.ReplaceAll(string(h.redeemShell), redeemNonceMark, nonce)))
}
