package handler

import (
	"context"
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// 本文件是防御中心「账号行为」一侧的接口：配置模拟、待处理数字、规则目录、账号判定与复核、案件。
// 读写都只要登录。

// BehaviorService 是这一侧用到的 service 方法；*service.Service 实现它。
type BehaviorService interface {
	Simulate(ctx context.Context, in service.Settings, days int) (service.SimResult, error)
	Attention(ctx context.Context) (service.Attention, error)
	RuleCatalog(ctx context.Context) ([]service.RuleStat, error)
	ListVerdicts(ctx context.Context, verdict string, pending bool, limit, offset int) ([]service.VerdictView, int64, error)
	ReviewVerdict(ctx context.Context, userID uuid.UUID, review string) error
	ListSubVerdicts(ctx context.Context, verdict string, pending bool, limit, offset int) ([]service.SubVerdictView, int64, error)
	ReviewSubVerdict(ctx context.Context, subID uuid.UUID, review string) error
	OpenCase(ctx context.Context, userID uuid.UUID, title, note string) (service.Case, error)
	ListCases(ctx context.Context, status string, userID *uuid.UUID, limit, offset int) ([]service.Case, int64, error)
	GetCase(ctx context.Context, id uuid.UUID) (service.CaseDetail, error)
	UpdateCase(ctx context.Context, id uuid.UUID, in service.UpdateCaseInput) (service.Case, error)
	AddSnapshot(ctx context.Context, caseID uuid.UUID) (service.Snapshot, error)
	CompareSnapshots(ctx context.Context, caseID, a, b uuid.UUID) (service.SnapshotDiff, error)
	SuspendFromCase(ctx context.Context, caseID uuid.UUID, reason string) error
	RestoreFromCase(ctx context.Context, caseID uuid.UUID) error
	ListReviewQueue(ctx context.Context, limit, offset int) ([]service.ReviewQueueItem, int64, error)
	ApproveWatchGroup(ctx context.Context, userID uuid.UUID, in service.ApproveWatchInput) (service.CanaryBindingView, error)
	ListCanaryBindings(ctx context.Context, status string, limit, offset int) ([]service.CanaryBindingView, int64, error)
	RollbackCanaryBinding(ctx context.Context, bindingID, reason string) (service.CanaryBindingView, error)
	ListCoUseDisconnects(ctx context.Context, activeOnly bool, limit, offset int) ([]service.CoUseDisconnectView, int64, error)
}

var _ BehaviorService = (*service.Service)(nil)

func (h *Handler) registerBehavior(v1 *gin.RouterGroup, k route.Kit) {
	v1.POST("/guard/simulate", k.RequireAuth, h.simulate)
	v1.GET("/guard/attention", k.RequireAuth, h.attention)
	v1.GET("/guard/behavior/rules", k.RequireAuth, h.ruleCatalog)
	v1.GET("/guard/verdicts", k.RequireAuth, h.listVerdicts)
	v1.POST("/guard/verdicts/:user_id/review", k.RequireAuth, k.Idempotency("guard_verdict_review"), h.reviewVerdict)
	v1.GET("/guard/reseller-verdicts", k.RequireAuth, h.listSubVerdicts)
	v1.POST("/guard/reseller-verdicts/:subscription_id/review", k.RequireAuth, k.Idempotency("guard_sub_verdict_review"), h.reviewSubVerdict)
	v1.GET("/guard/cases", k.RequireAuth, h.listCases)
	v1.POST("/guard/cases", k.RequireAuth, k.Idempotency("guard_case_open"), h.openCase)
	v1.GET("/guard/cases/:id", k.RequireAuth, h.getCase)
	v1.PATCH("/guard/cases/:id", k.RequireAuth, k.Idempotency("guard_case_update"), h.updateCase)
	v1.POST("/guard/cases/:id/snapshots", k.RequireAuth, k.Idempotency("guard_case_snapshot"), h.addSnapshot)
	v1.GET("/guard/cases/:id/diff", k.RequireAuth, h.diffSnapshots)
	v1.POST("/guard/cases/:id/suspend", k.RequireAuth, k.Idempotency("guard_case_suspend"), h.suspendFromCase)
	v1.POST("/guard/cases/:id/restore", k.RequireAuth, k.Idempotency("guard_case_restore"), h.restoreFromCase)
	h.registerGuardV2(v1, k)
}

func (h *Handler) behavior() BehaviorService { return h.svc }

func idParam(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return uuid.Nil, false
	}
	return id, true
}

// ---------------------------------------------------------------- 配置模拟

type simulateRequest struct {
	settingsRequest
	Days int `json:"days"`
}

type simBucketDTO struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type simSourceDTO struct {
	IP       string `json:"ip"`
	Count    int    `json:"count"`
	Reason   string `json:"reason"`
	Accounts int    `json:"accounts"`
}

type simulateResponse struct {
	Days          int            `json:"days"`
	Rows          int            `json:"rows"`
	Truncated     bool           `json:"truncated"`
	Pass          int            `json:"pass"`
	Observe       int            `json:"observe"`
	WouldHoneypot int            `json:"would_honeypot"`
	WouldBlock    int            `json:"would_block"`
	IPs           int            `json:"ips"`
	Accounts      int            `json:"accounts"`
	ByReason      []simBucketDTO `json:"by_reason"`
	Top           []simSourceDTO `json:"top"`
}

func (h *Handler) simulate(c *gin.Context) {
	var req simulateRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	in := service.Settings{
		Mode: req.Mode, SubIPPerMinute: req.SubIPPerMinute, BlockDatacenter: req.BlockDatacenter, BlockScanner: req.BlockScanner,
		ScoreObserve: req.ScoreObserve, ScoreHoneypot: req.ScoreHoneypot, ScoreBlock: req.ScoreBlock,
		SiteIPPerMinute: req.SiteIPPerMinute, SiteBlockDatacenter: req.SiteBlockDatacenter, SiteBlockScanner: req.SiteBlockScanner,
		AlertHitsPerHour: req.AlertHitsPerHour, AlertLeakIPs: req.AlertLeakIPs,
	}
	r, err := h.behavior().Simulate(c.Request.Context(), in, req.Days)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := simulateResponse{Days: r.Days, Rows: r.Rows, Truncated: r.Truncated, Pass: r.Pass, Observe: r.Observe,
		WouldHoneypot: r.WouldHoneypot, WouldBlock: r.WouldBlock, IPs: r.IPs, Accounts: r.Accounts,
		ByReason: make([]simBucketDTO, 0, len(r.ByReason)), Top: make([]simSourceDTO, 0, len(r.Top))}
	for _, b := range r.ByReason {
		out.ByReason = append(out.ByReason, simBucketDTO(b))
	}
	for _, t := range r.Top {
		out.Top = append(out.Top, simSourceDTO(t))
	}
	httpx.OK(c, out)
}

// ---------------------------------------------------------------- 待处理数字、规则目录

type attentionResponse struct {
	Watch      int64 `json:"watch"`
	WouldBan   int64 `json:"would_ban"`
	OpenCases  int64 `json:"open_cases"`
	Challenged int64 `json:"challenged_24h"`
	WouldBlock int64 `json:"would_block_24h"`
}

func (h *Handler) attention(c *gin.Context) {
	a, err := h.behavior().Attention(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, attentionResponse{Watch: a.Watch, WouldBan: a.WouldBan, OpenCases: a.OpenCases, Challenged: a.Challenged, WouldBlock: a.WouldBlock})
}

type ruleDefDTO struct {
	Code      string `json:"code"`
	Name      string `json:"name"`
	Family    string `json:"family"`
	Weight    int    `json:"weight"`
	Strong    bool   `json:"strong"`
	Desc      string `json:"desc"`
	Threshold string `json:"threshold"`
	Accounts  int64  `json:"accounts"`
}

func (h *Handler) ruleCatalog(c *gin.Context) {
	rows, err := h.behavior().RuleCatalog(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]ruleDefDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, ruleDefDTO{Code: r.Code, Name: r.Name, Family: r.Family, Weight: r.Weight, Strong: r.Strong, Desc: r.Desc, Threshold: r.Threshold, Accounts: r.Accounts})
	}
	httpx.OK(c, ruleCatalogResponse{Rules: out})
}

// ---------------------------------------------------------------- 账号判定

type hitDTO struct {
	Code     string          `json:"code"`
	Name     string          `json:"name"`
	Family   string          `json:"family"`
	Score    int             `json:"score"`
	Evidence json.RawMessage `json:"evidence"`
	Since    time.Time       `json:"since"`
}

type verdictDTO struct {
	UserID               uuid.UUID       `json:"user_id"`
	Email                string          `json:"email"`
	Verdict              string          `json:"verdict"`
	Score                int             `json:"score"`
	Rules                int             `json:"rules"`
	Strong               bool            `json:"strong"`
	Disposition          string          `json:"disposition"`
	PrimaryTrack         string          `json:"primary_track"`
	LeakScore            int             `json:"leak_score"`
	AbuseScore           int             `json:"abuse_score"`
	ResellScore          int             `json:"resell_score"`
	ManualReviewRequired bool            `json:"manual_review_required"`
	ArchiveOnlyNote      string          `json:"archive_only_note"`
	V2Evidence           json.RawMessage `json:"v2_evidence,omitempty"`
	UpdatedAt            time.Time       `json:"updated_at"`
	Review               string          `json:"review"`
	ReviewedAt           *time.Time      `json:"reviewed_at"`
	ReviewedUntil        *time.Time      `json:"reviewed_until"`
	OpenCase             *uuid.UUID      `json:"open_case"`
	Hits                 []hitDTO        `json:"hits"`
}

func (h *Handler) listVerdicts(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, listDefault, listMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, err := h.behavior().ListVerdicts(c.Request.Context(), c.Query("verdict"), c.Query("pending") == "1", limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]verdictDTO, 0, len(rows))
	for _, v := range rows {
		out = append(out, verdictToDTO(v))
	}
	httpx.OK(c, verdictsResponse{Verdicts: out, Total: total})
}

type reviewRequest struct {
	Review string `json:"review" binding:"max=32"`
}

func (h *Handler) reviewVerdict(c *gin.Context) {
	id, ok := idParam(c, "user_id")
	if !ok {
		return
	}
	var req reviewRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.behavior().ReviewVerdict(c.Request.Context(), id, req.Review); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

// subVerdictDTO 是一份被标记的分销订阅：订阅 id、属主（分销商账号）与判定。
type subVerdictDTO struct {
	SubscriptionID uuid.UUID  `json:"subscription_id"`
	OwnerUserID    uuid.UUID  `json:"owner_user_id"`
	OwnerEmail     string     `json:"owner_email"`
	Verdict        string     `json:"verdict"`
	Score          int        `json:"score"`
	Rules          int        `json:"rules"`
	Strong         bool       `json:"strong"`
	UpdatedAt      time.Time  `json:"updated_at"`
	Review         string     `json:"review"`
	ReviewedAt     *time.Time `json:"reviewed_at"`
	ReviewedUntil  *time.Time `json:"reviewed_until"`
	Hits           []hitDTO   `json:"hits"`
}

type subVerdictsResponse struct {
	Verdicts []subVerdictDTO `json:"verdicts"`
	Total    int64           `json:"total"`
}

func (h *Handler) listSubVerdicts(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, listDefault, listMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, err := h.behavior().ListSubVerdicts(c.Request.Context(), c.Query("verdict"), c.Query("pending") == "1", limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]subVerdictDTO, 0, len(rows))
	for _, v := range rows {
		d := subVerdictDTO{SubscriptionID: v.SubscriptionID, OwnerUserID: v.OwnerUserID, OwnerEmail: v.OwnerEmail, Verdict: v.Verdict,
			Score: v.Score, Rules: v.Rules, Strong: v.Strong, UpdatedAt: v.UpdatedAt, Review: v.Review,
			ReviewedAt: v.ReviewedAt, ReviewedUntil: v.ReviewedUntil, Hits: make([]hitDTO, 0, len(v.Hits))}
		for _, x := range v.Hits {
			d.Hits = append(d.Hits, hitDTO(x))
		}
		out = append(out, d)
	}
	httpx.OK(c, subVerdictsResponse{Verdicts: out, Total: total})
}

func (h *Handler) reviewSubVerdict(c *gin.Context) {
	id, ok := idParam(c, "subscription_id")
	if !ok {
		return
	}
	var req reviewRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.behavior().ReviewSubVerdict(c.Request.Context(), id, req.Review); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type pullDayDTO struct {
	Day      string `json:"day"`
	Pulls    int    `json:"pulls"`
	Failures int    `json:"failures"`
	IPs      int    `json:"ips"`
}

// ---------------------------------------------------------------- 案件

type caseDTO struct {
	ID        uuid.UUID  `json:"id"`
	UserID    uuid.UUID  `json:"user_id"`
	Email     string     `json:"email"`
	Status    string     `json:"status"`
	Title     string     `json:"title"`
	Note      string     `json:"note"`
	OpenedAt  time.Time  `json:"opened_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at"`
	Revision  int        `json:"revision"`
	Snapshots int        `json:"snapshots"`
}

func caseToDTO(c service.Case) caseDTO {
	return caseDTO{ID: c.ID, UserID: c.UserID, Email: c.Email, Status: c.Status, Title: c.Title, Note: c.Note,
		OpenedAt: c.OpenedAt, UpdatedAt: c.UpdatedAt, ClosedAt: c.ClosedAt, Revision: c.Revision, Snapshots: c.Snapshots}
}

type snapshotDTO struct {
	ID       uuid.UUID       `json:"id"`
	TakenAt  time.Time       `json:"taken_at"`
	SHA256   string          `json:"sha256"`
	Intact   bool            `json:"intact"`
	Evidence json.RawMessage `json:"evidence"`
}

func snapshotToDTO(s service.Snapshot) snapshotDTO {
	return snapshotDTO{ID: s.ID, TakenAt: s.TakenAt, SHA256: s.SHA256, Intact: s.Intact, Evidence: s.Evidence}
}

func (h *Handler) listCases(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, listDefault, listMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	var uid *uuid.UUID
	if v := c.Query("user_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"user_id": "不是有效的用户 id"}))
			return
		}
		uid = &id
	}
	rows, total, err := h.behavior().ListCases(c.Request.Context(), c.Query("status"), uid, limit, offset)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := make([]caseDTO, 0, len(rows))
	for _, r := range rows {
		out = append(out, caseToDTO(r))
	}
	httpx.OK(c, casesResponse{Cases: out, Total: total})
}

type openCaseRequest struct {
	UserID uuid.UUID `json:"user_id" binding:"required"`
	Title  string    `json:"title" binding:"max=800"`
	Note   string    `json:"note" binding:"max=16000"`
}

func (h *Handler) openCase(c *gin.Context) {
	var req openCaseRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	cs, err := h.behavior().OpenCase(c.Request.Context(), req.UserID, req.Title, req.Note)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, caseToDTO(cs))
}

func (h *Handler) getCase(c *gin.Context) {
	id, ok := idParam(c, "id")
	if !ok {
		return
	}
	d, err := h.behavior().GetCase(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	snaps := make([]snapshotDTO, 0, len(d.Snapshots))
	for _, s := range d.Snapshots {
		snaps = append(snaps, snapshotToDTO(s))
	}
	httpx.OK(c, caseDetailResponse{Case: caseToDTO(d.Case), Snapshots: snaps})
}

type updateCaseRequest struct {
	Revision int     `json:"revision" binding:"required,min=1"`
	Title    *string `json:"title" binding:"omitempty,max=800"`
	Note     *string `json:"note" binding:"omitempty,max=16000"`
	Status   *string `json:"status" binding:"omitempty,max=32"`
}

func (h *Handler) updateCase(c *gin.Context) {
	id, ok := idParam(c, "id")
	if !ok {
		return
	}
	var req updateCaseRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	cs, err := h.behavior().UpdateCase(c.Request.Context(), id, service.UpdateCaseInput{Revision: req.Revision, Title: req.Title, Note: req.Note, Status: req.Status})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, caseToDTO(cs))
}

func (h *Handler) addSnapshot(c *gin.Context) {
	id, ok := idParam(c, "id")
	if !ok {
		return
	}
	s, err := h.behavior().AddSnapshot(c.Request.Context(), id)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, snapshotToDTO(s))
}

type diffEntryDTO struct {
	Path string          `json:"path"`
	From json.RawMessage `json:"from"`
	To   json.RawMessage `json:"to"`
}

func (h *Handler) diffSnapshots(c *gin.Context) {
	id, ok := idParam(c, "id")
	if !ok {
		return
	}
	a, errA := uuid.Parse(c.Query("a"))
	b, errB := uuid.Parse(c.Query("b"))
	if errA != nil || errB != nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"a": "要比较的两份快照 id（a 旧 b 新）"}))
		return
	}
	d, err := h.behavior().CompareSnapshots(c.Request.Context(), id, a, b)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	changes := make([]diffEntryDTO, 0, len(d.Changes))
	for _, x := range d.Changes {
		changes = append(changes, diffEntryDTO(x))
	}
	httpx.OK(c, diffResponse{A: snapshotToDTO(d.A), B: snapshotToDTO(d.B), Changes: changes})
}

type suspendRequest struct {
	Reason string `json:"reason" binding:"max=2000"`
}

func (h *Handler) suspendFromCase(c *gin.Context) {
	id, ok := idParam(c, "id")
	if !ok {
		return
	}
	var req suspendRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.behavior().SuspendFromCase(c.Request.Context(), id, req.Reason); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

func (h *Handler) restoreFromCase(c *gin.Context) {
	id, ok := idParam(c, "id")
	if !ok {
		return
	}
	if err := h.behavior().RestoreFromCase(c.Request.Context(), id); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type ruleCatalogResponse struct {
	Rules []ruleDefDTO `json:"rules"`
}

type verdictsResponse struct {
	Verdicts []verdictDTO `json:"verdicts"`
	Total    int64        `json:"total"`
}

type casesResponse struct {
	Cases []caseDTO `json:"cases"`
	Total int64     `json:"total"`
}

type caseDetailResponse struct {
	Case      caseDTO       `json:"case"`
	Snapshots []snapshotDTO `json:"snapshots"`
}

type diffResponse struct {
	A       snapshotDTO    `json:"a"`
	B       snapshotDTO    `json:"b"`
	Changes []diffEntryDTO `json:"changes"`
}
