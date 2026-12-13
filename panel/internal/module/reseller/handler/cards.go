package handler

// 分销礼品卡的 HTTP 层：分销中心开卡、卡列表、开卡记录、取一批卡密（要登录）；
// 公共兑换站的兑换、查询、重置（不用登录，按 IP 与按卡密限频）。

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/module/reseller/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// ScopeOpenCards 是批量开卡的幂等作用域（动钱）。
const ScopeOpenCards = "reseller_open_cards"

// 兑换站限频：每个 IP 每分钟、每 10 分钟；同一张卡每分钟（防止对一张卡反复重置）。
const (
	cardPerMinuteIP   = 10
	cardPer10MinIP    = 40
	cardPerMinuteCode = 10
)

// byCardCode 以卡密（规整后取摘要，不落明文）为限频键；读不到请求体时不按卡限。
func byCardCode(c *gin.Context) (string, bool) {
	code, ok := c.Get(cardCodeKey)
	if !ok {
		return "", false
	}
	s, _ := code.(string)
	if s == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8]), true
}

const cardCodeKey = "reseller_card_code"

type cardCodeRequest struct {
	Code string `json:"code"`
}

// bindCardCode 先读出卡密放进上下文（给按卡限频用），再交给后面的处理。
func bindCardCode(c *gin.Context) {
	var req cardCodeRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		c.Abort()
		return
	}
	norm := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(req.Code)))
	if norm == "" {
		httpx.Fail(c, errs.Invalid(map[string]string{"code": "请输入卡密"}))
		c.Abort()
		return
	}
	c.Set(cardCodeKey, norm)
	c.Set(cardCodeKey+"_raw", req.Code)
	c.Next()
}

func rawCode(c *gin.Context) string {
	v, _ := c.Get(cardCodeKey + "_raw")
	s, _ := v.(string)
	return s
}

// registerCards 注册分销礼品卡路由：前四条要登录（分销中心），后三条是公共兑换站。
func (h *Handler) registerCards(v1 *gin.RouterGroup, k route.Kit) {
	v1.POST("/me/reseller/cards/open", k.RequireAuth, k.Idempotency(ScopeOpenCards), h.openCards)
	v1.GET("/me/reseller/cards", k.RequireAuth, h.cards)
	v1.GET("/me/reseller/card-batches", k.RequireAuth, h.cardBatches)
	v1.GET("/me/reseller/card-batches/:id/codes", k.RequireAuth, h.cardCodes)

	ipMin := ratelimit.Dimension{Rule: ratelimit.PerMinute("reseller_card_ip", cardPerMinuteIP).StrictMode(), Key: ratelimit.ByIP}
	ip10 := ratelimit.Dimension{Rule: ratelimit.PerWindow("reseller_card_ip10", cardPer10MinIP, 10*time.Minute).StrictMode(), Key: ratelimit.ByIPPrefix}
	perCode := ratelimit.Dimension{Rule: ratelimit.PerMinute("reseller_card_code", cardPerMinuteCode).StrictMode(), Key: byCardCode}
	v1.POST("/reseller-cards/redeem", h.limit(ipMin, ip10), bindCardCode, h.limit(perCode), h.redeemCard)
	v1.POST("/reseller-cards/query", h.limit(ipMin, ip10), bindCardCode, h.limit(perCode), h.queryCard)
	v1.POST("/reseller-cards/reset", h.limit(ipMin, ip10), bindCardCode, h.limit(perCode), h.resetCard)
}

type openCardsRequest struct {
	PlanID  uuid.UUID `json:"plan_id"`
	PriceID uuid.UUID `json:"price_id"`
	Count   int       `json:"count"`
}

type openedCardsResponse struct {
	BatchID   string `json:"batch_id"`
	Count     int    `json:"count"`
	UnitPrice int64  `json:"unit_price"`
	Total     int64  `json:"total"`
}

func openedCardsFrom(o service.OpenedCards) (openedCardsResponse, error) {
	var cc cents
	out := openedCardsResponse{BatchID: o.BatchID.String(), Count: o.Count, UnitPrice: cc.of(o.UnitPrice), Total: cc.of(o.Total)}
	return out, cc.err
}

func openedCardsReply(o service.OpenedCards) (idemsvc.Response, error) {
	out, err := openedCardsFrom(o)
	if err != nil {
		return idemsvc.Response{}, err
	}
	return idemsvc.JSON(http.StatusCreated, out)
}

func (h *Handler) openCards(c *gin.Context) {
	var req openCardsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if req.PlanID == uuid.Nil || req.PriceID == uuid.Nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"price_id": "请选择套餐与时长"}))
		return
	}
	got, err := h.svc.OpenCards(c.Request.Context(), service.OpenCardsInput{PlanID: req.PlanID, PriceID: req.PriceID, Count: req.Count}, openedCardsReply)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out, err := openedCardsFrom(got)
	if err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, err))
		return
	}
	httpx.Created(c, out)
}

type cardDTO struct {
	ID           string     `json:"id"`
	BatchID      string     `json:"batch_id"`
	Code         string     `json:"code"`
	UnitPrice    int64      `json:"unit_price"`
	RedeemedAt   *time.Time `json:"redeemed_at"`
	CreatedAt    time.Time  `json:"created_at"`
	Subscription *itemDTO   `json:"subscription"`
}

type cardPageDTO struct {
	Items []cardDTO `json:"items"`
	Total int       `json:"total"`
}

func (h *Handler) cards(c *gin.Context) {
	f := service.CardListFilter{}
	switch c.Query("redeemed") {
	case "1":
		t := true
		f.Redeemed = &t
	case "0":
		no := false
		f.Redeemed = &no
	}
	if b := c.Query("batch_id"); b != "" {
		id, err := uuid.Parse(b)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"batch_id": "批次编号无效"}))
			return
		}
		f.BatchID = &id
	}
	limit, offset, err := pagination.Parse(c, 50, service.CardPageMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	f.Limit, f.Offset = limit, offset
	page, err := h.svc.Cards(c.Request.Context(), f)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	out := cardPageDTO{Items: make([]cardDTO, 0, len(page.Items)), Total: page.Total}
	for _, it := range page.Items {
		d := cardDTO{
			ID: it.ID.String(), BatchID: it.BatchID.String(), Code: it.Masked, UnitPrice: cc.of(it.UnitPrice),
			RedeemedAt: it.RedeemedAt, CreatedAt: it.CreatedAt,
		}
		if it.HasSub {
			s := itemFrom(it.Sub)
			d.Subscription = &s
		}
		out.Items = append(out.Items, d)
	}
	if cc.err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, cc.err))
		return
	}
	httpx.OK(c, out)
}

type cardBatchPageDTO struct {
	Items []cardBatchDTO `json:"items"`
	Total int            `json:"total"`
}

type cardCodesDTO struct {
	Codes []string `json:"codes"`
}

type cardBatchDTO struct {
	BatchID   string    `json:"batch_id"`
	CreatedAt time.Time `json:"created_at"`
	Count     int       `json:"count"`
	Redeemed  int       `json:"redeemed"`
	UnitPrice int64     `json:"unit_price"`
	PlanID    string    `json:"plan_id"`
}

func (h *Handler) cardBatches(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, 50, service.CardPageMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, err := h.svc.CardBatches(c.Request.Context(), limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	total := 0
	items := make([]cardBatchDTO, 0, len(rows))
	for _, r := range rows {
		total = r.Total
		items = append(items, cardBatchDTO{
			BatchID: r.BatchID.String(), CreatedAt: r.CreatedAt, Count: r.Count, Redeemed: r.Redeemed,
			UnitPrice: cc.of(r.UnitPrice), PlanID: r.PlanID.String(),
		})
	}
	if cc.err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, cc.err))
		return
	}
	httpx.OK(c, cardBatchPageDTO{Items: items, Total: total})
}

func (h *Handler) cardCodes(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	codes, err := h.svc.CardCodes(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, cardCodesDTO{Codes: codes})
}

// cardViewDTO 是兑换站上一张卡的情况。流量单位字节；traffic_limit 为 null 是不限。
type cardViewDTO struct {
	Code         string     `json:"code"`
	Plan         string     `json:"plan"`
	State        string     `json:"state"`
	PeriodEnd    *time.Time `json:"period_end"`
	Permanent    bool       `json:"permanent"`
	TrafficLimit *int64     `json:"traffic_limit"`
	TrafficUsed  int64      `json:"traffic_used"`
	RedeemedAt   *time.Time `json:"redeemed_at"`
	Link         string     `json:"link,omitempty"`
}

func cardViewFrom(v service.CardView) cardViewDTO {
	out := cardViewDTO{
		Code: v.Masked, Plan: v.PlanName, State: v.State, Permanent: v.Permanent,
		TrafficLimit: v.TrafficLimit, TrafficUsed: v.TrafficUsed, RedeemedAt: v.RedeemedAt, Link: v.Link,
	}
	// 待激活、永久的到期日不是真的到期日，不给
	if v.State != "pending" && !v.Permanent && !v.PeriodEnd.IsZero() {
		t := v.PeriodEnd
		out.PeriodEnd = &t
	}
	return out
}

func (h *Handler) redeemCard(c *gin.Context) {
	v, err := h.svc.RedeemCard(c.Request.Context(), rawCode(c))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, cardViewFrom(v))
}

func (h *Handler) queryCard(c *gin.Context) {
	v, err := h.svc.QueryCard(c.Request.Context(), rawCode(c))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, cardViewFrom(v))
}

func (h *Handler) resetCard(c *gin.Context) {
	v, err := h.svc.ResetCard(c.Request.Context(), rawCode(c))
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, cardViewFrom(v))
}
