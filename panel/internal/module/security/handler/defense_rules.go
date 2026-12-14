package handler

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// registerDefenseRules 注册防御规则的路由：读要登录；建、确认、撤销规则和改策略都要登录并防重试。
func (h *Handler) registerDefenseRules(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/node-defense/rules", k.RequireAuth, h.defenseRules)
	v1.POST("/node-defense/rules", k.RequireAuth, k.Idempotency("node_defense_rule_create"), h.createDefenseRule)
	v1.POST("/node-defense/rules/:id/confirm", k.RequireAuth, k.Idempotency("node_defense_rule_confirm"), h.confirmDefenseRule)
	v1.DELETE("/node-defense/rules/:id", k.RequireAuth, k.Idempotency("node_defense_rule_revoke"), h.revokeDefenseRule)
	v1.PUT("/node-defense/policy", k.RequireAuth, k.Idempotency("node_defense_policy_update"), h.updateDefensePolicy)
	// 权限组覆盖：读要登录；写同全局开关（防重试），原因选填
	v1.GET("/node-defense/groups", k.RequireAuth, h.defenseGroups)
	v1.PUT("/node-defense/groups", k.RequireAuth, k.Idempotency("node_defense_group_settings"), h.putDefenseGroup)
	v1.DELETE("/node-defense/groups/:pool_id", k.RequireAuth, k.Idempotency("node_defense_group_settings_delete"), h.deleteDefenseGroup)
}

type ruleEvidenceDTO struct {
	Code   string `json:"code"`
	Points int    `json:"points"`
	Detail string `json:"detail"`
}

type defenseRuleDTO struct {
	ID          int64             `json:"id"`
	Prefix      string            `json:"prefix"`
	Level       int               `json:"level"`
	Reason      int               `json:"reason"`
	Origin      string            `json:"origin"` // manual / auto
	Status      string            `json:"status"` // pending / active / revoked / expired
	Note        string            `json:"note"`
	Evidence    []ruleEvidenceDTO `json:"evidence"`
	Strikes     int               `json:"strikes"`
	TTLSeconds  int64             `json:"ttl_seconds"`
	Permanent   bool              `json:"permanent"` // 永久（只有 L5）：expires_at 是 9999-12-31，界面显示「永久」
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at"`
	ActivatedAt *time.Time        `json:"activated_at"`
	ConfirmedAt *time.Time        `json:"confirmed_at"`
	RevokedAt   *time.Time        `json:"revoked_at"`
}

func ruleFrom(r service.DefenseRule) defenseRuleDTO {
	ev := make([]ruleEvidenceDTO, 0, len(r.Evidence))
	for _, e := range r.Evidence {
		ev = append(ev, ruleEvidenceDTO{Code: e.Code, Points: e.Points, Detail: e.Detail})
	}
	return defenseRuleDTO{
		ID: r.ID, Prefix: r.Prefix.String(), Level: r.Level, Reason: r.Reason, Origin: r.Origin, Status: r.Status, Note: r.Note,
		Evidence: ev, Strikes: r.Strikes, TTLSeconds: int64(r.TTL / time.Second), Permanent: r.Permanent, CreatedAt: r.CreatedAt, ExpiresAt: r.ExpiresAt,
		ActivatedAt: utcPtr(r.ActivatedAt), ConfirmedAt: utcPtr(r.ConfirmedAt), RevokedAt: utcPtr(r.RevokedAt),
	}
}

type defenseBundleDTO struct {
	Seq        int64     `json:"seq"`
	KeyID      string    `json:"key_id"`
	IssuedAt   time.Time `json:"issued_at"`
	Rules      int       `json:"rules"`
	Manual     int       `json:"manual"`
	Auto       int       `json:"auto"`
	Policy     int       `json:"policy"`
	Skipped    int       `json:"skipped"`
	PolicyMode string    `json:"policy_mode"`
	Notes      []string  `json:"notes"`
}

type defensePolicyDTO struct {
	Key         string    `json:"key"`
	Mode        string    `json:"mode"`
	Revision    int64     `json:"revision"`
	Note        string    `json:"note"`
	UpdatedAt   time.Time `json:"updated_at"`
	IntelLoaded bool      `json:"intel_loaded"`
	GateOK      bool      `json:"gate_ok"`
	GateReasons []string  `json:"gate_reasons"`
	// RiskLevel 是手动切到强制执行的风险等级 1–4（service/defense_risk.go）；PUT 的响应里是 0（不现算，页面随后重读）。
	RiskLevel int `json:"risk_level"`
}

type rulesNodeDTO struct {
	ServerID      string    `json:"server_id"`
	Name          string    `json:"name"`
	ReportedAt    time.Time `json:"reported_at"`
	RulesSeq      int64     `json:"rules_seq"`
	RulesActive   int32     `json:"rules_active"`
	RulesRejected int64     `json:"rules_rejected"`
	BreakerTrips  int64     `json:"breaker_trips"`
	RuleDrops     int64     `json:"rule_drops"`
	WouldRuleDrop int64     `json:"would_rule_drop"`
	GreyApplied   int64     `json:"grey_applied"`
	WouldGrey     int64     `json:"would_grey"`
}

type greyListDTO struct {
	Name          string     `json:"name"`
	Loaded        bool       `json:"loaded"`
	Rows4         int        `json:"rows4"`
	Rows6         int        `json:"rows6"`
	FetchedAt     *time.Time `json:"fetched_at"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastError     string     `json:"last_error"`
	LastErrorAt   *time.Time `json:"last_error_at"`
	Failures      int        `json:"failures"`
	FellBack      bool       `json:"fell_back"`
	Stale         bool       `json:"stale"`
}

type greyCrowdSecDTO struct {
	Configured bool       `json:"configured"`
	Entries    int        `json:"entries"`
	Dropped    int        `json:"dropped"`
	SyncedAt   *time.Time `json:"synced_at"`
	LastError  string     `json:"last_error"`
}

// greylistDTO 是外部情报灰名单的策略与来源状态；不含任何密钥。Rules 是当前规则包里的灰名单条数。
type greylistDTO struct {
	Mode      string          `json:"mode"`
	Revision  int64           `json:"revision"`
	Note      string          `json:"note"`
	UpdatedAt time.Time       `json:"updated_at"`
	Rules     int             `json:"rules"`
	Lists     []greyListDTO   `json:"lists"`
	CrowdSec  greyCrowdSecDTO `json:"crowdsec"`
}

// defenseRulesResponse 是 GET /v1/node-defense/rules 的响应；列表没有数据时是 []，bundle 为 null 表示还没签发过规则包。
type defenseRulesResponse struct {
	SignerReady bool              `json:"signer_ready"`
	Bundle      *defenseBundleDTO `json:"bundle"`
	Policy      defensePolicyDTO  `json:"policy"`
	Greylist    greylistDTO       `json:"greylist"`
	Pending     int               `json:"pending"`
	Rules       []defenseRuleDTO  `json:"rules"`
	Nodes       []rulesNodeDTO    `json:"nodes"`
}

func greylistFrom(v service.RulesOverview) greylistDTO {
	g := v.Greylist
	out := greylistDTO{
		Mode: g.Policy.Mode, Revision: g.Policy.Revision, Note: g.Policy.Note, UpdatedAt: g.Policy.UpdatedAt,
		Lists: make([]greyListDTO, 0, len(g.Lists)),
		CrowdSec: greyCrowdSecDTO{
			Configured: g.CrowdSecConfigured, Entries: g.CrowdSecEntries, Dropped: g.CrowdSecDropped,
			SyncedAt: utcPtr(g.CrowdSecSyncedAt), LastError: g.CrowdSecLastError,
		},
	}
	if out.Mode == "" {
		out.Mode = service.DefenseModeOff
	}
	if b := v.Bundle; b != nil {
		out.Rules = max(0, b.Rules-b.Manual-b.Auto-b.Policy)
	}
	for _, l := range g.Lists {
		out.Lists = append(out.Lists, greyListDTO{
			Name: l.Name, Loaded: l.Loaded, Rows4: l.Rows4, Rows6: l.Rows6, FetchedAt: utcPtr(l.FetchedAt), LastSuccessAt: utcPtr(l.LastSuccessAt),
			LastError: l.LastError, LastErrorAt: utcPtr(l.LastErrorAt), Failures: l.Failures, FellBack: l.FellBack, Stale: l.Stale,
		})
	}
	return out
}

func rulesOverviewFrom(v service.RulesOverview) defenseRulesResponse {
	out := defenseRulesResponse{
		SignerReady: v.SignerReady, Pending: v.Pending,
		Policy: defensePolicyDTO{
			Key: v.Policy.Key, Mode: v.Policy.Mode, Revision: v.Policy.Revision, Note: v.Policy.Note, UpdatedAt: v.Policy.UpdatedAt,
			IntelLoaded: v.IntelLoaded, GateOK: v.GateOK, GateReasons: append([]string{}, v.GateReasons...), RiskLevel: int(v.Risk),
		},
		Greylist: greylistFrom(v),
		Rules:    make([]defenseRuleDTO, 0, len(v.Rules)),
		Nodes:    make([]rulesNodeDTO, 0, len(v.Nodes)),
	}
	if b := v.Bundle; b != nil {
		out.Bundle = &defenseBundleDTO{
			Seq: b.Seq, KeyID: b.KeyID, IssuedAt: b.IssuedAt, Rules: b.Rules, Manual: b.Manual, Auto: b.Auto, Policy: b.Policy,
			Skipped: b.Skipped, PolicyMode: b.PolicyMode, Notes: append([]string{}, b.Notes...),
		}
	}
	for _, r := range v.Rules {
		out.Rules = append(out.Rules, ruleFrom(r))
	}
	for _, n := range v.Nodes {
		out.Nodes = append(out.Nodes, rulesNodeDTO{
			ServerID: n.ServerID, Name: n.Name, ReportedAt: n.ReportedAt, RulesSeq: n.RulesSeq, RulesActive: n.RulesActive,
			RulesRejected: n.RulesRejected, BreakerTrips: n.BreakerTrips, RuleDrops: n.RuleDrops, WouldRuleDrop: n.WouldRuleDrop,
			GreyApplied: n.GreyApplied, WouldGrey: n.WouldGrey,
		})
	}
	return out
}

func (h *Handler) defenseRules(c *gin.Context) {
	v, err := h.svc.DefenseRulesOverview(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, rulesOverviewFrom(v))
}

// ttlFromSeconds 把请求里的秒数转成时长；负数或大到会溢出的取一个必然越界的值，让 service 按字段 422。
func ttlFromSeconds(n int64) time.Duration {
	if n < 0 || n > 366*24*3600 {
		return 1000 * 24 * time.Hour
	}
	return time.Duration(n) * time.Second
}

type ruleRequest struct {
	Prefix     string `json:"prefix"`
	Level      int    `json:"level"`
	TTLSeconds int64  `json:"ttl_seconds"`
	Permanent  bool   `json:"permanent"` // 只对 L5：true 时 ttl_seconds 忽略
	Note       string `json:"note"`
}

func (h *Handler) createDefenseRule(c *gin.Context) {
	var req ruleRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	r, err := h.svc.CreateDefenseRule(c.Request.Context(), service.DefenseRuleInput{
		Prefix: req.Prefix, Level: req.Level, TTL: ttlFromSeconds(req.TTLSeconds), Permanent: req.Permanent, Note: req.Note,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, ruleFrom(r))
}

func ruleID(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		httpx.Fail(c, errs.New(errs.NotFound))
		return 0, false
	}
	return id, true
}

type confirmRequest struct {
	TTLSeconds int64  `json:"ttl_seconds"`
	Note       string `json:"note"`
}

// confirmDefenseRule 确认一条自动提议的规则；ttl_seconds 缺省时用提议里的有效期，note 是必填的确认原因。
func (h *Handler) confirmDefenseRule(c *gin.Context) {
	var req confirmRequest
	if c.Request.ContentLength != 0 {
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	id, ok := ruleID(c)
	if !ok {
		return
	}
	var ttl time.Duration
	if req.TTLSeconds != 0 {
		ttl = ttlFromSeconds(req.TTLSeconds)
	}
	r, err := h.svc.ConfirmDefenseRule(c.Request.Context(), id, ttl, req.Note)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, ruleFrom(r))
}

// ruleDeleteRequest 是撤销规则（或驳回提议）的请求体：只带原因。
type ruleDeleteRequest struct {
	Note string `json:"note"`
}

func (h *Handler) revokeDefenseRule(c *gin.Context) {
	id, ok := ruleID(c)
	if !ok {
		return
	}
	// 没有请求体时原因按空处理（原因选填），不写成 400
	var req ruleDeleteRequest
	if c.Request.ContentLength != 0 {
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if err := h.svc.RevokeDefenseRule(c.Request.Context(), id, req.Note); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

type policyRequest struct {
	// Key 缺省或 cn_datacenter 是国内机房策略；greylist 是外部情报灰名单策略。
	Key  string `json:"key"`
	Mode string `json:"mode"`
	Note string `json:"note"`
	// AckLevel、ConfirmText 只在国内机房策略切到 enforce 时用：页面看到的风险等级与危险等级下手输的确认语（service/defense_risk.go）。
	AckLevel    int    `json:"ack_level"`
	ConfirmText string `json:"confirm_text"`
}

func (h *Handler) updateDefensePolicy(c *gin.Context) {
	var req policyRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	var p service.DefensePolicy
	var err error
	switch req.Key {
	case "", service.PolicyCNDatacenter:
		p, err = h.svc.UpdateDefensePolicyCN(c.Request.Context(), req.Mode, req.Note, service.EnforceAck{Level: service.RiskLevel(req.AckLevel), ConfirmText: req.ConfirmText})
	case service.PolicyGreylist:
		p, err = h.svc.UpdateDefensePolicyGreylist(c.Request.Context(), req.Mode, req.Note)
	default:
		err = errs.Invalid(map[string]string{"key": "只能是 cn_datacenter 或 greylist"})
	}
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, defensePolicyDTO{
		Key: p.Key, Mode: p.Mode, Revision: p.Revision, Note: p.Note, UpdatedAt: p.UpdatedAt, GateReasons: []string{},
	})
}

// defenseGroupDTO 是一个权限组的开关覆盖；pool_name 来自权限组表，disabled 表示池已停用。
type defenseGroupDTO struct {
	PoolID    string    `json:"pool_id"`
	PoolName  string    `json:"pool_name"`
	Mode      string    `json:"mode"`
	Level2    string    `json:"level2"`
	Level3    string    `json:"level3"`
	Level4    string    `json:"level4"`
	Level5    string    `json:"level5"`
	Revision  int64     `json:"revision"`
	Note      string    `json:"note"`
	UpdatedAt time.Time `json:"updated_at"`
	Disabled  bool      `json:"disabled"`
}

type defenseGroupsResponse struct {
	Groups []defenseGroupDTO `json:"groups"`
}

// defenseGroupRequest 是写池覆盖的请求体：pool_id 与五项取值都必填，原因选填，多余字段 422。
type defenseGroupRequest struct {
	PoolID string `json:"pool_id"`
	Mode   string `json:"mode"`
	Level2 string `json:"level2"`
	Level3 string `json:"level3"`
	Level4 string `json:"level4"`
	Level5 string `json:"level5"`
	Note   string `json:"note"`
}

// defenseGroupDeleteRequest 是撤覆盖的请求体：只带原因。
type defenseGroupDeleteRequest struct {
	Note string `json:"note"`
}

func defenseGroupFrom(g service.DefenseGroupSettings) defenseGroupDTO {
	return defenseGroupDTO{
		PoolID: g.PoolID.String(), PoolName: g.PoolName, Mode: g.Mode, Level2: g.Level2, Level3: g.Level3, Level4: g.Level4, Level5: g.Level5,
		Revision: g.Revision, Note: g.Note, UpdatedAt: g.UpdatedAt.UTC(), Disabled: g.Disabled,
	}
}

// defenseGroups 返回全部权限组的开关覆盖（GET /v1/node-defense/groups；没有覆盖时 groups 是 []）。
func (h *Handler) defenseGroups(c *gin.Context) {
	groups, err := h.svc.DefenseGroupSettings(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := defenseGroupsResponse{Groups: make([]defenseGroupDTO, 0, len(groups))}
	for _, g := range groups {
		out.Groups = append(out.Groups, defenseGroupFrom(g))
	}
	httpx.OK(c, out)
}

// putDefenseGroup 新增或修改一个池的覆盖（PUT /v1/node-defense/groups）。
// 池的覆盖与全局开关一样影响真实流量，所以同样防重试、写原因。
func (h *Handler) putDefenseGroup(c *gin.Context) {
	var req defenseGroupRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	poolID, err := uuid.Parse(req.PoolID)
	if err != nil {
		httpx.Fail(c, errs.Invalid(map[string]string{"pool_id": "不是合法的权限组 ID"}))
		return
	}
	g, err := h.svc.UpsertDefenseGroupSettings(c.Request.Context(), service.DefenseGroupInput{
		PoolID: poolID, Mode: req.Mode, Level2: req.Level2, Level3: req.Level3, Level4: req.Level4, Level5: req.Level5, Note: req.Note,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, defenseGroupFrom(g))
}

// deleteDefenseGroup 撤掉一个池的覆盖（DELETE /v1/node-defense/groups/:pool_id），原因选填。
func (h *Handler) deleteDefenseGroup(c *gin.Context) {
	poolID, err := uuid.Parse(c.Param("pool_id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req defenseGroupDeleteRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	if err := h.svc.DeleteDefenseGroupSettings(c.Request.Context(), poolID, req.Note); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}
