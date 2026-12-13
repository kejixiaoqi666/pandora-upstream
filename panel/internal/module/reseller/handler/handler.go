// Package handler 是 reseller 模块的 HTTP 层：用户端「分销中心」（申请、总览、品牌名、列表、批量开、批量续、销毁、换链接）
// 与后台「分销」（申请审核、分销商）。金额一律整数分。分销设置在 settings 模块（v1/settings/reseller）。
package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/reseller/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// Service 是 handler 用到的 reseller service 方法；*service.Service 实现它。
type Service interface {
	MyReseller(ctx context.Context) (service.Me, error)
	Apply(ctx context.Context, in service.ApplyInput) (service.ApplicationView, error)
	SetBrand(ctx context.Context, brand string) error
	SetTelegram(ctx context.Context, raw string) error
	SetCustomLines(ctx context.Context, lines []string) error
	SetIntro(ctx context.Context, intro, about string) error
	OpenCards(ctx context.Context, in service.OpenCardsInput, reply func(service.OpenedCards) (idemsvc.Response, error)) (service.OpenedCards, error)
	Cards(ctx context.Context, f service.CardListFilter) (service.CardPage, error)
	CardBatches(ctx context.Context, limit, offset int) ([]service.CardBatch, error)
	CardCodes(ctx context.Context, batchID uuid.UUID) ([]string, error)
	RedeemCard(ctx context.Context, code string) (service.CardView, error)
	QueryCard(ctx context.Context, code string) (service.CardView, error)
	ResetCard(ctx context.Context, code string) (service.CardView, error)
	UsageDigest(context.Context, uuid.UUID) (subsvc.UsageDigest, error)
	PlanChoices(context.Context) ([]subsvc.ResellerChoice, error)
	Subscriptions(ctx context.Context, f subsvc.ResellerFilter) (subsvc.ResellerPage, error)
	Open(ctx context.Context, in service.OpenInput, reply func(service.Opened) (idemsvc.Response, error)) (service.Opened, error)
	Renew(ctx context.Context, in service.RenewInput, reply func(service.Renewed) (idemsvc.Response, error)) (service.Renewed, error)
	Destroy(ctx context.Context, id uuid.UUID, reply func(decimal.Decimal) (idemsvc.Response, error)) (decimal.Decimal, error)
	DestroyPreview(ctx context.Context, id uuid.UUID) (ordersvc.ResellerDestroyPreview, error)
	Rotate(ctx context.Context, id uuid.UUID) (string, error)
	PauseSubscription(ctx context.Context, id uuid.UUID) error
	ResumeSubscription(ctx context.Context, id uuid.UUID) error
	EnsureAccounts(ctx context.Context) (service.AccountsResult, error)
	MyStats(ctx context.Context) (service.Stats, error)
	SubscriptionDetail(ctx context.Context, id uuid.UUID) (service.Detail, error)
	AccountPasswords(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]identitysvc.ResellerAccountInfo, error)
	SetAccountPassword(ctx context.Context, id uuid.UUID, password string) (string, error)
	RevokeAccountSessions(ctx context.Context, id uuid.UUID) error
	AdminApplications(ctx context.Context, status string, limit, offset int) (service.ApplicationPage, error)
	Approve(ctx context.Context, id uuid.UUID, in service.ApproveInput) error
	Reject(ctx context.Context, id uuid.UUID, reason string) error
	AdminResellers(ctx context.Context, status string, limit, offset int) (service.ResellerPage, error)
	AdminUpdateReseller(ctx context.Context, userID uuid.UUID, in service.ResellerUpdate) error
}

var _ Service = (*service.Service)(nil)
var _ route.Module = (*Handler)(nil)

// 幂等作用域：开、续、销毁动钱；换链接重发会再换一次，同样挂幂等。
const (
	ScopeOpen    = "reseller_open"
	ScopeRenew   = "reseller_renew"
	ScopeDestroy = "reseller_destroy"
	ScopeRotate  = "reseller_rotate"
)

// Handler 是 reseller 模块的 HTTP 入口。
// applyPerHour 是每个账号每小时最多提交几次分销申请（驳回后可再申请；同时只有一条待审由库约束兜底）。
const applyPerHour = 5

// accountsPerMinute 是每个账号每分钟最多点几次「补建账号」（每次最多建一批，Argon2 算口令哈希不便宜）。
const accountsPerMinute = 6

// Handler 是分销中心的路由。lim 为 nil 时不挂限流（单测用）。
type Handler struct {
	svc Service
	lim *ratelimit.Limiter
	// redeemShell 是构建出的礼品卡兑换页（redeem_page.go）；nil 时 /redeem 回 404
	redeemShell []byte
}

// New 构造 Handler。
func New(svc Service, lim *ratelimit.Limiter) *Handler { return &Handler{svc: svc, lim: lim} }

// limit 挂限流；没有 Limiter 时放行。
func (h *Handler) limit(dims ...ratelimit.Dimension) gin.HandlerFunc {
	if h.lim == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return h.lim.Middleware(dims...)
}

// byAccount 以登录主体的用户 ID 为限流键。
func byAccount(c *gin.Context) (string, bool) {
	p, ok := authn.FromGin(c)
	if !ok {
		return "", false
	}
	return p.UserID.String(), true
}

// RegisterPublic 注册用户端「分销中心」路由（均需登录）。
func (h *Handler) RegisterPublic(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/me/reseller", k.RequireAuth, h.me)
	v1.POST("/me/reseller/apply", k.RequireAuth,
		h.limit(ratelimit.Dimension{Rule: ratelimit.PerWindow("reseller_apply", applyPerHour, time.Hour), Key: byAccount}), h.apply)
	v1.POST("/me/reseller/brand", k.RequireAuth, h.setBrand)
	v1.POST("/me/reseller/telegram", k.RequireAuth, h.setTelegram)
	v1.POST("/me/reseller/custom-lines", k.RequireAuth, h.setCustomLines)
	v1.POST("/me/reseller/intro", k.RequireAuth, h.setIntro)
	v1.GET("/me/reseller/stats", k.RequireAuth, h.stats)
	v1.POST("/me/reseller/accounts", k.RequireAuth, h.limit(ratelimit.Dimension{Rule: ratelimit.PerWindow("reseller_accounts", accountsPerMinute, time.Minute), Key: byAccount}), h.ensureAccounts)
	v1.GET("/me/reseller/plans-owned", k.RequireAuth, h.planChoices)
	v1.GET("/me/reseller/subscriptions/:id/usage", k.RequireAuth, h.usageDigest)
	v1.GET("/me/reseller/subscriptions/:id/detail", k.RequireAuth, h.detail)
	v1.POST("/me/reseller/subscriptions/:id/password", k.RequireAuth, h.limit(ratelimit.Dimension{Rule: ratelimit.PerWindow("reseller_account_password", passwordPerMinute, time.Minute), Key: byAccount}), h.setPassword)
	v1.POST("/me/reseller/subscriptions/:id/sessions/revoke", k.RequireAuth, h.limit(ratelimit.Dimension{Rule: ratelimit.PerWindow("reseller_account_kick", passwordPerMinute, time.Minute), Key: byAccount}), h.revokeSessions)
	v1.GET("/me/reseller/subscriptions", k.RequireAuth, h.subscriptions)
	v1.POST("/me/reseller/open", k.RequireAuth, k.Idempotency(ScopeOpen), h.open)
	v1.POST("/me/reseller/renew", k.RequireAuth, k.Idempotency(ScopeRenew), h.renew)
	v1.GET("/me/reseller/subscriptions/:id/destroy-preview", k.RequireAuth, h.destroyPreview)
	v1.POST("/me/reseller/subscriptions/:id/destroy", k.RequireAuth, k.Idempotency(ScopeDestroy), h.destroy)
	v1.POST("/me/reseller/subscriptions/:id/rotate", k.RequireAuth, k.Idempotency(ScopeRotate), h.rotate)
	// 暂停 / 恢复订阅链接：同值重发回 409，不挂幂等
	v1.POST("/me/reseller/subscriptions/:id/pause", k.RequireAuth, h.pause)
	v1.POST("/me/reseller/subscriptions/:id/resume", k.RequireAuth, h.resume)
	h.registerCards(v1, k)
}

// RegisterAdmin 注册后台「分销」路由（均需登录；不分权限）。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/reseller/applications", k.RequireAuth, h.adminApplications)
	v1.POST("/reseller/applications/:id/approve", k.RequireAuth, h.approve)
	v1.POST("/reseller/applications/:id/reject", k.RequireAuth, h.reject)
	v1.GET("/resellers", k.RequireAuth, h.adminResellers)
	v1.PATCH("/resellers/:id", k.RequireAuth, h.updateReseller)
}

// pathID 解析路径里的 :id；格式不对按不存在处理。
func pathID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return uuid.Nil, false
	}
	return id, true
}

// cents 把金额换成整数分，记下第一个换算错误。
type cents struct{ err error }

func (cc *cents) of(d decimal.Decimal) int64 {
	n, err := money.ToCents(d)
	if err != nil && cc.err == nil {
		cc.err = err
	}
	return n
}

// ---- 用户端 ----

type applicationDTO struct {
	ID             string  `json:"id"`
	Contact        string  `json:"contact"`
	Channel        string  `json:"channel"`
	ExpectedVolume string  `json:"expected_volume"`
	Status         string  `json:"status"`
	RejectReason   string  `json:"reject_reason"`
	CreatedAt      string  `json:"created_at"`
	ReviewedAt     *string `json:"reviewed_at"`
	// UserID、Email 只在后台列表里有
	UserID string `json:"user_id,omitempty"`
	Email  string `json:"email,omitempty"`
}

func toApplicationDTO(a service.ApplicationView, admin bool) applicationDTO {
	out := applicationDTO{
		ID: a.ID.String(), Contact: a.Contact, Channel: a.Channel, ExpectedVolume: a.ExpectedVolume,
		Status: a.Status, RejectReason: a.RejectReason, CreatedAt: a.CreatedAt.UTC().Format(time.RFC3339),
	}
	if a.ReviewedAt != nil {
		s := a.ReviewedAt.UTC().Format(time.RFC3339)
		out.ReviewedAt = &s
	}
	if admin {
		out.UserID, out.Email = a.UserID.String(), a.Email
	}
	return out
}

type countsDTO struct {
	Pending int `json:"pending"`
	Live    int `json:"live"`
	Expired int `json:"expired"`
	Ended   int `json:"ended"`
	// Unlinked 是还没建挂靠账号的份数（不含已停用的）
	Unlinked int `json:"unlinked"`
}

type meResponse struct {
	Enabled     bool            `json:"enabled"`
	Application *applicationDTO `json:"application"`
	Status      string          `json:"status"`
	BrandName   string          `json:"brand_name"`
	TelegramURL string          `json:"telegram_url"`
	Intro       string          `json:"intro"`
	About       string          `json:"about"`
	CustomLines []string        `json:"custom_lines"`
	DiscountBP  int             `json:"discount_bp"`
	DailyLimit  int             `json:"daily_limit"`
	Balance     int64           `json:"balance"`
	Counts      countsDTO       `json:"counts"`
}

func (h *Handler) me(c *gin.Context) {
	m, err := h.svc.MyReseller(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var cc cents
	out := meResponse{
		Enabled: m.Enabled, Status: m.Status, BrandName: m.BrandName, TelegramURL: m.TelegramURL, Intro: m.Intro, About: m.About, CustomLines: linesOrEmpty(m.CustomLines),
		DiscountBP: m.DiscountBP, DailyLimit: m.DailyLimit,
		Balance: cc.of(m.Balance),
		Counts:  countsDTO{Pending: m.Counts.Pending, Live: m.Counts.Live, Expired: m.Counts.Expired, Ended: m.Counts.Ended, Unlinked: m.Counts.Unlinked},
	}
	if m.Application != nil {
		a := toApplicationDTO(*m.Application, false)
		out.Application = &a
	}
	if cc.err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, cc.err))
		return
	}
	httpx.OK(c, out)
}

type applyRequest struct {
	Contact        string `json:"contact"`
	Channel        string `json:"channel"`
	ExpectedVolume string `json:"expected_volume"`
}

func (h *Handler) apply(c *gin.Context) {
	var req applyRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	a, err := h.svc.Apply(c.Request.Context(), service.ApplyInput{Contact: req.Contact, Channel: req.Channel, ExpectedVolume: req.ExpectedVolume})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, toApplicationDTO(a, false))
}

type brandRequest struct {
	BrandName string `json:"brand_name"`
}

func (h *Handler) setBrand(c *gin.Context) {
	var req brandRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.SetBrand(c.Request.Context(), req.BrandName); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type telegramRequest struct {
	TelegramURL string `json:"telegram_url"`
}

func (h *Handler) setTelegram(c *gin.Context) {
	var req telegramRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.SetTelegram(c.Request.Context(), req.TelegramURL); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type introRequest struct {
	Intro string `json:"intro"`
	About string `json:"about"`
}

func (h *Handler) setIntro(c *gin.Context) {
	var req introRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.SetIntro(c.Request.Context(), req.Intro, req.About); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type itemDTO struct {
	ID            string  `json:"id"`
	Label         string  `json:"label"`
	PlanID        string  `json:"plan_id"`
	PlanName      string  `json:"plan_name"`
	State         string  `json:"state"`
	PeriodEnd     *string `json:"period_end"`
	Link          string  `json:"link"`
	LastFetchedAt *string `json:"last_fetched_at"`
	TrafficLimit  *int64  `json:"traffic_limit"`
	TrafficUsed   int64   `json:"traffic_used"`
	CreatedAt     string  `json:"created_at"`
	// AccountEmail 是挂靠账号邮箱；还没建为空串
	AccountEmail string  `json:"account_email"`
	AccountID    *string `json:"account_id"`
	// AccountStatus 是挂靠账号状态（active、disabled、deleted）；还没建为空串
	AccountStatus string `json:"account_status"`
	// AccountPassword 是分销商能看的口令；客户已改密、账号已注销或还没建为 null
	AccountPassword *string `json:"account_password"`
	// PausedBy 是订阅链接暂停来源：system 长期未用、reseller 自己停的、admin 后台停的（后台停的分销商恢复不了）；
	// 没暂停为 null（前端 schema 只收 null 或三个来源值，空串会让整个列表校验失败）
	PausedBy *string `json:"paused_by"`
}

type listResponse struct {
	Items []itemDTO `json:"items"`
	Total int       `json:"total"`
}

func (h *Handler) subscriptions(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, 50, subsvc.ResellerPageMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	page, err := h.svc.Subscriptions(c.Request.Context(), subsvc.ResellerFilter{
		Plan: c.Query("plan_id"), Kind: c.Query("kind"), Expiry: c.Query("expiry"), Q: c.Query("q"), State: c.Query("state"), Limit: limit, Offset: offset,
		// 不认识的排序按默认（新开的在前）；account=none 只要还没账号的；shared=1 只要疑似分享的
		Sort: c.Query("sort"), NoAccount: c.Query("account") == "none", Shared: c.Query("shared") == "1",
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := listResponse{Items: make([]itemDTO, 0, len(page.Items)), Total: page.Total}
	accIDs := make([]uuid.UUID, 0, len(page.Items))
	for _, it := range page.Items {
		d := itemFrom(it)
		if it.AccountID != nil {
			accIDs = append(accIDs, *it.AccountID)
		}
		out.Items = append(out.Items, d)
	}
	if err := h.accountFields(c, out.Items, accIDs); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, out)
}

// itemFrom 把一份分销订阅转成列表项（不含挂靠账号的口令与状态，那两项由 accountFields 另补）。
func itemFrom(it subsvc.ResellerItem) itemDTO {
	d := itemDTO{
		ID: it.ID.String(), Label: it.Label, PlanID: it.PlanID.String(), PlanName: it.PlanName, State: it.State,
		Link: it.Link, TrafficLimit: it.TrafficLimit, TrafficUsed: it.TrafficUsed, CreatedAt: it.CreatedAt.UTC().Format(time.RFC3339), AccountEmail: it.AccountEmail,
	}
	if it.PausedBy != "" {
		by := it.PausedBy
		d.PausedBy = &by
	}
	// 待激活的期末是占位，不给；永久的也不给（前端写「长期有效」）
	if it.State != "pending" && !it.Permanent {
		s := it.PeriodEnd.UTC().Format(time.RFC3339)
		d.PeriodEnd = &s
	}
	if it.LastFetchedAt != nil {
		s := it.LastFetchedAt.UTC().Format(time.RFC3339)
		d.LastFetchedAt = &s
	}
	if it.AccountID != nil {
		s := it.AccountID.String()
		d.AccountID = &s
	}
	return d
}

type openRequest struct {
	PlanID  uuid.UUID `json:"plan_id"`
	PriceID uuid.UUID `json:"price_id"`
	Count   int       `json:"count"`
	Labels  []string  `json:"labels"`
}

type openedResponse struct {
	SubscriptionIDs []string `json:"subscription_ids"`
	UnitPrice       int64    `json:"unit_price"`
	Total           int64    `json:"total"`
}

func openedFrom(o service.Opened) (openedResponse, error) {
	var cc cents
	out := openedResponse{SubscriptionIDs: make([]string, 0, len(o.SubscriptionIDs)), UnitPrice: cc.of(o.UnitPrice), Total: cc.of(o.Total)}
	for _, id := range o.SubscriptionIDs {
		out.SubscriptionIDs = append(out.SubscriptionIDs, id.String())
	}
	return out, cc.err
}

func openedReply(o service.Opened) (idemsvc.Response, error) {
	out, err := openedFrom(o)
	if err != nil {
		return idemsvc.Response{}, err
	}
	return idemsvc.JSON(http.StatusCreated, out)
}

func (h *Handler) open(c *gin.Context) {
	var req openRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if req.PlanID == uuid.Nil || req.PriceID == uuid.Nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"price_id": "请选择套餐与时长"}))
		return
	}
	got, err := h.svc.Open(c.Request.Context(), service.OpenInput{PlanID: req.PlanID, PriceID: req.PriceID, Count: req.Count, Labels: req.Labels}, openedReply)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out, err := openedFrom(got)
	if err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, err))
		return
	}
	httpx.Created(c, out)
}

type renewRequest struct {
	SubscriptionIDs []uuid.UUID `json:"subscription_ids"`
	Links           []string    `json:"links"`
	PriceID         *uuid.UUID  `json:"price_id"`
}

type renewedResponse struct {
	Count int   `json:"count"`
	Total int64 `json:"total"`
}

func renewedFrom(r service.Renewed) (renewedResponse, error) {
	var cc cents
	out := renewedResponse{Count: r.Count, Total: cc.of(r.Total)}
	return out, cc.err
}

func renewedReply(r service.Renewed) (idemsvc.Response, error) {
	out, err := renewedFrom(r)
	if err != nil {
		return idemsvc.Response{}, err
	}
	return idemsvc.JSON(http.StatusOK, out)
}

func (h *Handler) renew(c *gin.Context) {
	var req renewRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	got, err := h.svc.Renew(c.Request.Context(), service.RenewInput{SubscriptionIDs: req.SubscriptionIDs, Links: req.Links, PriceID: req.PriceID}, renewedReply)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out, err := renewedFrom(got)
	if err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, err))
		return
	}
	httpx.OK(c, out)
}

type destroyedResponse struct {
	Refund int64 `json:"refund"`
}

func destroyedReply(d decimal.Decimal) (idemsvc.Response, error) {
	n, err := money.ToCents(d)
	if err != nil {
		return idemsvc.Response{}, err
	}
	return idemsvc.JSON(http.StatusOK, destroyedResponse{Refund: n})
}

func (h *Handler) destroy(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	refund, err := h.svc.Destroy(c.Request.Context(), id, destroyedReply)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	n, err := money.ToCents(refund)
	if err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, err))
		return
	}
	httpx.OK(c, destroyedResponse{Refund: n})
}

// destroyPreviewResponse 是销毁前的预估。rule：flat_window = 激活后 7 天内全退、之后不退（永久且不限流量的一次性套餐），
// prorated = 按用量折算；refund 是预计退回余额的整数分；activation_pending 为真时客户还没用过，原数退回；
// window_remaining_seconds 只有 flat_window 有（向上取整到秒：大于 0 就还能全额退；过了 7 天是 0，待激活是整 7 天），prorated 为 null。
// 有未完成的续费或变更单时与销毁同样回 409。
type destroyPreviewResponse struct {
	Rule                   string `json:"rule"`
	Refund                 int64  `json:"refund"`
	ActivationPending      bool   `json:"activation_pending"`
	WindowRemainingSeconds *int64 `json:"window_remaining_seconds"`
}

func (h *Handler) destroyPreview(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	got, err := h.svc.DestroyPreview(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	n, err := money.ToCents(got.Refund)
	if err != nil {
		httpx.Fail(c, errs.Wrap(errs.Internal, err))
		return
	}
	out := destroyPreviewResponse{Rule: got.Rule, Refund: n, ActivationPending: got.ActivationPending}
	if got.Rule == ordersvc.ResellerRefundFlatWindow {
		// 向上取整：还剩不到 1 秒时仍是全额退，不能显示成 0
		secs := int64((got.WindowRemaining + time.Second - 1) / time.Second)
		out.WindowRemainingSeconds = &secs
	}
	httpx.OK(c, out)
}

type rotatedResponse struct {
	Link string `json:"link"`
}

func (h *Handler) rotate(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	link, err := h.svc.Rotate(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, rotatedResponse{Link: link})
}

func (h *Handler) pause(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	if err := h.svc.PauseSubscription(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

func (h *Handler) resume(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	if err := h.svc.ResumeSubscription(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

// ---- 后台 ----

type applicationsResponse struct {
	Items   []applicationDTO `json:"items"`
	Total   int64            `json:"total"`
	Pending int64            `json:"pending"`
}

func (h *Handler) adminApplications(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, 20, 100)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	page, err := h.svc.AdminApplications(c.Request.Context(), c.Query("status"), limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := applicationsResponse{Items: make([]applicationDTO, 0, len(page.Items)), Total: page.Total, Pending: page.Pending}
	for _, a := range page.Items {
		out.Items = append(out.Items, toApplicationDTO(a, true))
	}
	httpx.OK(c, out)
}

// approveRequest 是通过申请时一并定的条件，请求体可省：省掉或某项为 null 都是跟统一值。
type approveRequest struct {
	// DiscountBP 是专属折扣（万分比），0 到 9000
	DiscountBP *int `json:"discount_bp"`
	// DailyLimit 是专属每天上限（份）
	DailyLimit *int `json:"daily_limit"`
	// ConfirmAboveUnified 确认专属折扣比统一折扣更优惠；没确认时这种折扣回 409（fields.reason = discount_above_unified）
	ConfirmAboveUnified bool `json:"confirm_above_unified"`
}

func (h *Handler) approve(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req approveRequest
	if c.Request.ContentLength != 0 {
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if err := h.svc.Approve(c.Request.Context(), id, service.ApproveInput{DiscountBP: req.DiscountBP, DailyLimit: req.DailyLimit, ConfirmAboveUnified: req.ConfirmAboveUnified}); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type rejectRequest struct {
	Reason string `json:"reason"`
}

func (h *Handler) reject(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req rejectRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.Reject(c.Request.Context(), id, req.Reason); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type resellerDTO struct {
	UserID    string `json:"user_id"`
	Email     string `json:"email"`
	Status    string `json:"status"`
	BrandName string `json:"brand_name"`
	// TelegramURL 是分销商填的 TG 群链接，空串 = 没填
	TelegramURL string `json:"telegram_url"`
	// CustomLines 是分销商填的自定义线路，[] = 没填
	CustomLines []string `json:"custom_lines"`
	Note        string   `json:"note"`
	// DiscountBP 是专属折扣（万分比）；null = 跟统一折扣
	DiscountBP *int `json:"discount_bp"`
	// DailyLimit 是专属每天上限（份）；null = 跟统一上限
	DailyLimit *int   `json:"daily_limit"`
	ApprovedAt string `json:"approved_at"`
}

type resellersResponse struct {
	Items []resellerDTO `json:"items"`
	Total int64         `json:"total"`
}

func (h *Handler) adminResellers(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, 20, 100)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	page, err := h.svc.AdminResellers(c.Request.Context(), c.Query("status"), limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := resellersResponse{Items: make([]resellerDTO, 0, len(page.Items)), Total: page.Total}
	for _, m := range page.Items {
		out.Items = append(out.Items, resellerDTO{
			UserID: m.UserID.String(), Email: m.Email, Status: m.Status, BrandName: m.BrandName, TelegramURL: m.TelegramURL, CustomLines: linesOrEmpty(m.CustomLines),
			Note: m.Note, DiscountBP: m.DiscountBP, DailyLimit: m.DailyLimit, ApprovedAt: m.ApprovedAt.UTC().Format(time.RFC3339),
		})
	}
	httpx.OK(c, out)
}

// updateResellerRequest 的 discount_bp、daily_limit 各有三种：不传 = 不改，null = 改回跟统一值，整数 = 专属值。
type updateResellerRequest struct {
	Status     *string         `json:"status"`
	Note       *string         `json:"note"`
	DiscountBP json.RawMessage `json:"discount_bp"`
	DailyLimit json.RawMessage `json:"daily_limit"`
	// ClearTelegram 为 true 是清掉分销商的 TG 群链接（后台只能清，不能代填）
	ClearTelegram bool `json:"clear_telegram_url"`
	// CustomLines 不传 = 不改，[] = 清掉
	CustomLines *[]string `json:"custom_lines"`
	// ConfirmAboveUnified 同 approveRequest
	ConfirmAboveUnified bool `json:"confirm_above_unified"`
}

// optionalInt 把三态字段的原文解开：set 为 false 是没传；set 为 true 时 v 为 nil 是 null。
func optionalInt(raw json.RawMessage, field, problem string) (v *int, set bool, err error) {
	if len(raw) == 0 {
		return nil, false, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, true, nil
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, false, errs.Invalid(map[string]string{field: problem})
	}
	return &n, true, nil
}

// update 把请求解成 service 的改动；没传的项为 nil。
func (r updateResellerRequest) update() (service.ResellerUpdate, error) {
	out := service.ResellerUpdate{
		Status: r.Status, Note: r.Note, ClearTelegram: r.ClearTelegram, CustomLines: r.CustomLines, ConfirmAboveUnified: r.ConfirmAboveUnified,
	}
	bp, set, err := optionalInt(r.DiscountBP, "discount_bp", "折扣要填整数（万分比）或留空跟统一折扣")
	if err != nil {
		return out, err
	}
	if set {
		out.Discount = &service.DiscountUpdate{BP: bp}
	}
	n, set, err := optionalInt(r.DailyLimit, "daily_limit", "每天上限要填整数或留空跟统一上限")
	if err != nil {
		return out, err
	}
	if set {
		out.DailyLimit = &service.DailyLimitUpdate{N: n}
	}
	return out, nil
}

func (h *Handler) updateReseller(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	var req updateResellerRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	in, err := req.update()
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.AdminUpdateReseller(c.Request.Context(), id, in); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

func (h *Handler) usageDigest(c *gin.Context) {
	id, ok := pathID(c)
	if !ok {
		return
	}
	v, e := h.svc.UsageDigest(c.Request.Context(), id)
	if e != nil {
		httpx.Fail(c, e)
		return
	}
	httpx.OK(c, v)
}
func (h *Handler) planChoices(c *gin.Context) {
	v, e := h.svc.PlanChoices(c.Request.Context())
	if e != nil {
		httpx.Fail(c, e)
		return
	}
	httpx.OK(c, v)
}
