// Package handler 是 security 模块（安全板块，2026-11-12 由 guard 改名）的 HTTP 层：后台的总览统计、设置、名单与拦截事件。
// 判定本身不走 HTTP：订阅拉取等入口直接调 service 的 Check。
package handler

import (
	"context"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/pagination"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// Service 是 handler 用到的 service 方法；*service.Service 实现它。
type Service interface {
	BehaviorService
	ProfileService
	ProbeService
	DefenseService
	InsiderService
	InsiderAccountService
	WatchGroupService
	LookupRequest(context.Context, string) (service.RequestLookup, error)
	GetSettings(ctx context.Context) (service.Settings, error)
	SaveSettings(ctx context.Context, in service.Settings, reason string) (service.Settings, error)
	ListRules(ctx context.Context, f service.RuleFilter) ([]service.Rule, int64, error)
	AddRules(ctx context.Context, in service.AddRulesInput) (service.AddRulesResult, error)
	DeleteRule(ctx context.Context, id uuid.UUID, reason string) error
	ListEvents(ctx context.Context, f service.EventFilter) ([]service.Event, int64, error)
	Overview(ctx context.Context, hours int) (service.Overview, error)
	TopHits(ctx context.Context, hours int) (service.TopHits, error)
	AuditRules(ctx context.Context, days int) ([]service.AuditRuleFacts, error)
	Analyze(ctx context.Context, days int) (service.Analysis, error)
	ChallengeConfig(ctx context.Context) (provider, siteKey string, ok bool, err error)
	SolveChallenge(ctx context.Context, ip, token string) error
}

var _ Service = (*service.Service)(nil)
var _ route.Module = (*Handler)(nil)

const (
	listDefault = 50
	listMax     = 200
)

// Handler 是 security 模块的 HTTP 入口。
type Handler struct {
	svc Service
	lim *ratelimit.Limiter // nil 时不挂限流（单测用）
}

// New 构造 Handler；lim 给不要登录的挑战接口限流。
func New(svc Service, lim *ratelimit.Limiter) *Handler { return &Handler{svc: svc, lim: lim} }

// RegisterAdmin 注册后台路由。读写都只要登录。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	h.registerBehavior(v1, k)
	h.registerProfile(v1, k)
	h.registerDefense(v1, k)
	h.registerInsiders(v1, k)
	h.registerInsiderAccounts(v1, k)
	h.registerWatchGroups(v1, k)
	v1.GET("/guard/overview", k.RequireAuth, h.overview)
	v1.GET("/guard/top", k.RequireAuth, h.topHits)
	v1.GET("/guard/audit-rules", k.RequireAuth, h.auditRules)
	v1.GET("/guard/settings", k.RequireAuth, h.getSettings)
	v1.PUT("/guard/settings", k.RequireAuth, k.Idempotency("guard_settings_save"), h.putSettings)
	v1.GET("/guard/rules", k.RequireAuth, h.listRules)
	v1.POST("/guard/rules", k.RequireAuth, k.Idempotency("guard_rule_add"), h.addRules)
	v1.DELETE("/guard/rules/:id", k.RequireAuth, k.Idempotency("guard_rule_delete"), h.deleteRule)
	v1.GET("/guard/events", k.RequireAuth, h.listEvents)
	v1.GET("/guard/gateway-history", k.RequireAuth, h.gatewayHistory)
	v1.GET("/guard/request-lookup", k.RequireAuth, h.requestLookup)
	v1.GET("/guard/ip-analysis", k.RequireAuth, h.ipAnalysis)
	v1.GET("/guard/probes", k.RequireAuth, h.probes)
	h.registerChallenge(v1)
}

// registerChallenge 挂挑战接口：不要登录、不经防御判定（被要求验证的人正是进不了登录的人），所以各自按来源限流（challenge.go）。
func (h *Handler) registerChallenge(v1 *gin.RouterGroup) {
	v1.GET("/guard/challenge", h.challengeConfigLimit(), h.challengeConfig)
	v1.POST("/guard/challenge", h.challengeSolveLimit(), h.solveChallenge)
}

// RegisterPublic 用户端的挑战接口。
func (h *Handler) RegisterPublic(v1 *gin.RouterGroup, _ route.Kit) { h.registerChallenge(v1) }

type settingsDTO struct {
	Mode                   string    `json:"mode"`
	SubIPPerMinute         int       `json:"sub_ip_per_minute"`
	BlockDatacenter        bool      `json:"block_datacenter"`
	BlockScanner           bool      `json:"block_scanner"`
	ScoreObserve           int       `json:"score_observe"`
	ScoreHoneypot          int       `json:"score_honeypot"`
	ScoreBlock             int       `json:"score_block"`
	SiteIPPerMinute        int       `json:"site_ip_per_minute"`
	SiteBlockDatacenter    bool      `json:"site_block_datacenter"`
	SiteBlockScanner       bool      `json:"site_block_scanner"`
	SiteChallenge          bool      `json:"site_challenge"`
	SiteRequireIPv4        bool      `json:"site_require_ipv4"`
	SubEnumLimit           int       `json:"sub_enum_limit"`
	SubWatermark           bool      `json:"sub_watermark"`
	InsiderGroupSNI        bool      `json:"insider_group_sni"`
	AlertHitsPerHour       int       `json:"alert_hits_per_hour"`
	AlertLeakIPs           int       `json:"alert_leak_ips"`
	SubDailyPullLimit      int       `json:"sub_daily_pull_limit"`
	AutoBan                bool      `json:"auto_ban"`
	AutoBanHits            int       `json:"auto_ban_hits"`
	AutoBanMinutes         int       `json:"auto_ban_minutes"`
	BlockReport            bool      `json:"block_report"`
	CouseDisconnect        bool      `json:"couse_disconnect"`
	CouseDisconnectMinutes int       `json:"couse_disconnect_minutes"`
	UpdatedAt              time.Time `json:"updated_at"`
}

type settingsRequest struct {
	Mode                   string `json:"mode"`
	SubIPPerMinute         int    `json:"sub_ip_per_minute"`
	BlockDatacenter        bool   `json:"block_datacenter"`
	BlockScanner           bool   `json:"block_scanner"`
	ScoreObserve           int    `json:"score_observe"`
	ScoreHoneypot          int    `json:"score_honeypot"`
	ScoreBlock             int    `json:"score_block"`
	SiteIPPerMinute        int    `json:"site_ip_per_minute"`
	SiteBlockDatacenter    bool   `json:"site_block_datacenter"`
	SiteBlockScanner       bool   `json:"site_block_scanner"`
	SiteChallenge          bool   `json:"site_challenge"`
	SiteRequireIPv4        bool   `json:"site_require_ipv4"`
	SubEnumLimit           int    `json:"sub_enum_limit"`
	SubWatermark           bool   `json:"sub_watermark"`
	InsiderGroupSNI        bool   `json:"insider_group_sni"`
	AlertHitsPerHour       int    `json:"alert_hits_per_hour"`
	AlertLeakIPs           int    `json:"alert_leak_ips"`
	SubDailyPullLimit      int    `json:"sub_daily_pull_limit"`
	AutoBan                bool   `json:"auto_ban"`
	AutoBanHits            int    `json:"auto_ban_hits"`
	AutoBanMinutes         int    `json:"auto_ban_minutes"`
	BlockReport            bool   `json:"block_report"`
	CouseDisconnect        bool   `json:"couse_disconnect"`
	CouseDisconnectMinutes int    `json:"couse_disconnect_minutes"`
	Reason                 string `json:"reason"`
}

func (h *Handler) getSettings(c *gin.Context) {
	st, err := h.svc.GetSettings(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, settingsDTO(st))
}

func (h *Handler) putSettings(c *gin.Context) {
	var req settingsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	st, err := h.svc.SaveSettings(c.Request.Context(), service.Settings{
		Mode: req.Mode, SubIPPerMinute: req.SubIPPerMinute, BlockDatacenter: req.BlockDatacenter, BlockScanner: req.BlockScanner,
		ScoreObserve: req.ScoreObserve, ScoreHoneypot: req.ScoreHoneypot, ScoreBlock: req.ScoreBlock,
		SiteIPPerMinute: req.SiteIPPerMinute, SiteBlockDatacenter: req.SiteBlockDatacenter, SiteBlockScanner: req.SiteBlockScanner, SiteChallenge: req.SiteChallenge, SiteRequireIPv4: req.SiteRequireIPv4, SubEnumLimit: req.SubEnumLimit, SubWatermark: req.SubWatermark, InsiderGroupSNI: req.InsiderGroupSNI,
		AlertHitsPerHour: req.AlertHitsPerHour, AlertLeakIPs: req.AlertLeakIPs,
		SubDailyPullLimit: req.SubDailyPullLimit, AutoBan: req.AutoBan, AutoBanHits: req.AutoBanHits, AutoBanMinutes: req.AutoBanMinutes, BlockReport: req.BlockReport,
		CouseDisconnect: req.CouseDisconnect, CouseDisconnectMinutes: req.CouseDisconnectMinutes,
	}, req.Reason)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, settingsDTO(st))
}

type ruleDTO struct {
	ID        uuid.UUID  `json:"id"`
	Kind      string     `json:"kind"`
	Action    string     `json:"action"`
	Scope     string     `json:"scope"`
	Value     string     `json:"value"`
	Note      string     `json:"note"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	Source    string     `json:"source"`
}

type rulesResponse struct {
	Rules []ruleDTO `json:"rules"`
	Total int64     `json:"total"`
}

func (h *Handler) listRules(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, listDefault, listMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, err := h.svc.ListRules(c.Request.Context(), service.RuleFilter{
		Kind: c.Query("kind"), Action: c.Query("action"), Scope: c.Query("scope"), Q: c.Query("q"), Limit: limit, Offset: offset,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := rulesResponse{Rules: make([]ruleDTO, 0, len(rows)), Total: total}
	for _, r := range rows {
		out.Rules = append(out.Rules, ruleDTO(r))
	}
	httpx.OK(c, out)
}

type addRulesRequest struct {
	Kind   string   `json:"kind"`
	Action string   `json:"action"`
	Scope  string   `json:"scope"`
	Note   string   `json:"note"`
	Reason string   `json:"reason"`
	Values []string `json:"values"`
	// 多少分钟后自动失效；不填或 0 = 永久
	ExpiresMinutes int `json:"expires_minutes"`
}

type addRulesResponse struct {
	Added    int      `json:"added"`
	Existing int      `json:"existing"`
	Invalid  []string `json:"invalid"`
}

func (h *Handler) addRules(c *gin.Context) {
	var req addRulesRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	res, err := h.svc.AddRules(c.Request.Context(), service.AddRulesInput{Kind: req.Kind, Action: req.Action, Scope: req.Scope, Note: req.Note, Reason: req.Reason, Values: req.Values, ExpiresMinutes: req.ExpiresMinutes})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	if res.Invalid == nil {
		res.Invalid = []string{}
	}
	httpx.Created(c, addRulesResponse(res))
}

type deleteRuleRequest struct {
	Reason string `json:"reason"`
}

func (h *Handler) deleteRule(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req deleteRuleRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.DeleteRule(c.Request.Context(), id, req.Reason); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type eventDTO struct {
	ID        uuid.UUID `json:"id"`
	RequestID *string   `json:"request_id"`
	At        time.Time `json:"at"`
	Scope     string    `json:"scope"`
	Verdict   string    `json:"verdict"`
	Reason    string    `json:"reason"`
	IP        string    `json:"ip"`
	UserAgent string    `json:"user_agent"`
	// Detail 是命中时的补充：按来源网络判的写 AS 名
	Detail string `json:"detail"`
	// TokenHash 只给前 12 位，够认同一个令牌、又拼不出名单条目
	TokenHash string `json:"token_hash"`
	// UserID / Email 是令牌主人（含已吊销的凭据）；认不出为 null 与空串
	UserID *uuid.UUID `json:"user_id"`
	Email  string     `json:"email"`
}

type eventsResponse struct {
	Events []eventDTO `json:"events"`
	Total  int64      `json:"total"`
}

func (h *Handler) listEvents(c *gin.Context) {
	limit, offset, err := pagination.Parse(c, listDefault, listMax)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	rows, total, err := h.svc.ListEvents(c.Request.Context(), service.EventFilter{Scope: c.Query("scope"), Verdict: c.Query("verdict"), Limit: limit, Offset: offset})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := eventsResponse{Events: make([]eventDTO, 0, len(rows)), Total: total}
	for _, e := range rows {
		out.Events = append(out.Events, eventToDTO(e))
	}
	httpx.OK(c, out)
}

type totalsDTO struct {
	Pass          int64 `json:"pass"`
	WouldBlock    int64 `json:"would_block"`
	Blocked       int64 `json:"blocked"`
	Observe       int64 `json:"observe"`
	WouldHoneypot int64 `json:"would_honeypot"`
	Honeypot      int64 `json:"honeypot"`
	Challenged    int64 `json:"challenged"`
}

type trendDTO struct {
	Hour          time.Time `json:"hour"`
	Pass          int64     `json:"pass"`
	WouldBlock    int64     `json:"would_block"`
	Blocked       int64     `json:"blocked"`
	Observe       int64     `json:"observe"`
	WouldHoneypot int64     `json:"would_honeypot"`
	Honeypot      int64     `json:"honeypot"`
	Challenged    int64     `json:"challenged"`
}

type scopeStatsDTO struct {
	Totals  totalsDTO        `json:"totals"`
	Trend   []trendDTO       `json:"trend"`
	Reasons map[string]int64 `json:"reasons"`
}

type overviewDTO struct {
	Mode  string                   `json:"mode"`
	Hours int                      `json:"hours"`
	Scope map[string]scopeStatsDTO `json:"scope"`
}

func (h *Handler) overview(c *gin.Context) {
	hours := 24
	if raw := c.Query("hours"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"hours": "格式不正确"}))
			return
		}
		hours = v
	}
	ov, err := h.svc.Overview(c.Request.Context(), hours)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := overviewDTO{Mode: ov.Mode, Hours: ov.Hours, Scope: map[string]scopeStatsDTO{}}
	for name, ss := range ov.Scope {
		d := scopeStatsDTO{Totals: totalsDTO(ss.Totals), Trend: make([]trendDTO, 0, len(ss.Trend)), Reasons: ss.Reasons}
		for _, p := range ss.Trend {
			d.Trend = append(d.Trend, trendDTO(p))
		}
		out.Scope[name] = d
	}
	httpx.OK(c, out)
}

type bucketDTO struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	IPs     int    `json:"ips"`
	Fetches int    `json:"fetches"`
}

type analysisDTO struct {
	Days      int         `json:"days"`
	IPs       int         `json:"ips"`
	Fetches   int         `json:"fetches"`
	Truncated bool        `json:"truncated"`
	Kinds     []bucketDTO `json:"kinds"`
	Regions   []bucketDTO `json:"regions"`
	TopASNs   []bucketDTO `json:"top_asns"`
	Countries []bucketDTO `json:"countries"`
}

func bucketsFrom(in []service.Bucket) []bucketDTO {
	out := make([]bucketDTO, 0, len(in))
	for _, b := range in {
		out = append(out, bucketDTO(b))
	}
	return out
}

func (h *Handler) ipAnalysis(c *gin.Context) {
	days := 7
	if raw := c.Query("days"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			httpx.Fail(c, errs.Invalid(map[string]string{"days": "格式不正确"}))
			return
		}
		days = v
	}
	a, err := h.svc.Analyze(c.Request.Context(), days)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, analysisDTO{
		Days: a.Days, IPs: a.IPs, Fetches: a.Fetches, Truncated: a.Truncated,
		Kinds: bucketsFrom(a.Kinds), Regions: bucketsFrom(a.Regions), TopASNs: bucketsFrom(a.TopASNs), Countries: bucketsFrom(a.Countries),
	})
}
