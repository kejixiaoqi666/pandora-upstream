package handler

import (
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// registerDefenseExempt 注册误判回放与基础设施豁免的路由：读要登录；增删豁免要登录并防重试。
func (h *Handler) registerDefenseExempt(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/node-defense/replay", k.RequireAuth, h.defenseReplay)
	v1.GET("/node-defense/exemptions", k.RequireAuth, h.defenseExemptions)
	v1.POST("/node-defense/exemptions", k.RequireAuth, k.Idempotency("node_defense_exemption_create"), h.createDefenseExemption)
	v1.DELETE("/node-defense/exemptions/:id", k.RequireAuth, k.Idempotency("node_defense_exemption_delete"), h.deleteDefenseExemption)
	v1.POST("/node-defense/own-sources", k.RequireAuth, k.Idempotency("node_defense_own_create"), h.createDefenseOwn)
	v1.DELETE("/node-defense/own-sources/:id", k.RequireAuth, k.Idempotency("node_defense_own_delete"), h.deleteDefenseOwn)
}

type replaySourceDTO struct {
	Source     string          `json:"source"`
	Class      defenseClassDTO `json:"class"`
	FirstSeen  time.Time       `json:"first_seen"`
	LastSeen   time.Time       `json:"last_seen"`
	Hits       int64           `json:"hits"`
	Exemption  string          `json:"exemption"` // "" / manual / infra
	ExemptNote string          `json:"exempt_note"`
	// OwnID 非空表示标成了「自己的机器」（不是豁免）；OwnNote 是标记的备注。
	OwnID   *string `json:"own_id"`
	OwnNote string  `json:"own_note"`
	// Blockable 为真表示「封国内机房」会封这个来源。
	Blockable bool `json:"blockable"`
}

// replayResponse 是 GET /v1/node-defense/replay 的响应。observed_since 为 null 表示还没开始记录。
type replayResponse struct {
	ObservedSince      *time.Time `json:"observed_since"`
	ObservedDays       int        `json:"observed_days"`
	MinDays            int        `json:"min_days"`
	DomesticTotal      int        `json:"domestic_total"`
	Uncovered          int        `json:"uncovered"`
	HighUncovered      int        `json:"high_uncovered"`
	OverseasDatacenter int        `json:"overseas_datacenter"`
	OwnMarked          int        `json:"own_marked"`
	GateOK             bool       `json:"gate_ok"`
	GateReasons        []string   `json:"gate_reasons"`
	// RiskLevel 是手动切到强制执行的风险等级 1、3、4（service/defense_risk.go）。
	RiskLevel int               `json:"risk_level"`
	Sources   []replaySourceDTO `json:"sources"`
}

func (h *Handler) defenseReplay(c *gin.Context) {
	r, err := h.svc.DomesticDatacenterReplay(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, replayFrom(r))
}

func sourceText(s string) string {
	if strings.Contains(s, ":") {
		return s + "/64"
	}
	return s
}

func replayFrom(r service.ReplayReport) replayResponse {
	out := replayResponse{
		ObservedSince: utcPtr(r.ObservedSince), ObservedDays: r.ObservedDays, MinDays: service.DefenseReplayMinDays,
		DomesticTotal: r.DomesticTotal, Uncovered: r.Uncovered, HighUncovered: r.HighUncovered,
		OverseasDatacenter: r.OverseasDatacenter, OwnMarked: r.OwnMarked,
		GateOK: r.GateOK, RiskLevel: int(r.Risk),
		GateReasons: append([]string{}, r.GateReasons...),
		Sources:     make([]replaySourceDTO, 0, len(r.DomesticSources)),
	}
	for _, s := range r.DomesticSources {
		ev := s.Class.Evidence
		if ev == nil {
			ev = []string{}
		}
		var ownID *string
		if s.Own {
			id := s.OwnID.String()
			ownID = &id
		}
		out.Sources = append(out.Sources, replaySourceDTO{
			Source: sourceText(s.Source),
			Class: defenseClassDTO{Kind: string(s.Class.Kind), Confidence: string(s.Class.Confidence), Domestic: s.Class.Domestic,
				ASN: s.Class.ASN, ASName: s.Class.ASName, Country: s.Class.Country, Evidence: ev},
			FirstSeen: s.FirstSeen, LastSeen: s.LastSeen, Hits: s.Hits,
			Exemption: string(s.Exemption), ExemptNote: s.ExemptNote, OwnID: ownID, OwnNote: s.OwnNote,
			Blockable: s.Blockable,
		})
	}
	return out
}

type exemptionDTO struct {
	ID        string     `json:"id"`
	Prefix    string     `json:"prefix"`
	Note      string     `json:"note"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at"`
	Active    bool       `json:"active"`
}

// exemptionsResponse：manual 是人工登记的网段（含已到期的）；infra 是自家服务器公网地址（只读，从服务器表推出）。
type exemptionsResponse struct {
	Manual []exemptionDTO `json:"manual"`
	Infra  []string       `json:"infra"`
	// Own 是「自己的机器」标记（不是豁免）。
	Own []ownSourceDTO `json:"own"`
	// Hosts 是按域名的人工豁免（含已到期的）：addrs 是最近一次成功解析的地址，解析失败时 resolve_error 有原因、addrs 保持上一次。
	Hosts []exemptionHostDTO `json:"hosts"`
}

type exemptionHostDTO struct {
	ID           string     `json:"id"`
	Hostname     string     `json:"hostname"`
	Note         string     `json:"note"`
	CreatedAt    time.Time  `json:"created_at"`
	ExpiresAt    *time.Time `json:"expires_at"`
	Active       bool       `json:"active"`
	Addrs        []string   `json:"addrs"`
	ResolvedAt   *time.Time `json:"resolved_at"`
	ResolveError string     `json:"resolve_error"`
}

func exemptionHostFrom(e service.ExemptionHost) exemptionHostDTO {
	addrs := make([]string, 0, len(e.Addrs))
	for _, a := range e.Addrs {
		addrs = append(addrs, a.String())
	}
	return exemptionHostDTO{ID: e.ID.String(), Hostname: e.Hostname, Note: e.Note, CreatedAt: e.CreatedAt.UTC(), ExpiresAt: utcPtr(e.ExpiresAt),
		Active: e.Active, Addrs: addrs, ResolvedAt: utcPtr(e.ResolvedAt), ResolveError: e.ResolveError}
}

type ownSourceDTO struct {
	ID        string    `json:"id"`
	Prefix    string    `json:"prefix"`
	Note      string    `json:"note"`
	CreatedAt time.Time `json:"created_at"`
}

func ownFrom(o service.OwnSource) ownSourceDTO {
	return ownSourceDTO{ID: o.ID.String(), Prefix: o.Prefix.String(), Note: o.Note, CreatedAt: o.CreatedAt.UTC()}
}

func exemptionFrom(e service.Exemption) exemptionDTO {
	return exemptionDTO{ID: e.ID.String(), Prefix: e.Prefix.String(), Note: e.Note, CreatedAt: e.CreatedAt.UTC(), ExpiresAt: utcPtr(e.ExpiresAt), Active: e.Active}
}

func (h *Handler) defenseExemptions(c *gin.Context) {
	v, err := h.svc.ExemptionOverview(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	out := exemptionsResponse{Manual: make([]exemptionDTO, 0, len(v.Manual)), Infra: append([]string{}, v.Infra...), Own: make([]ownSourceDTO, 0, len(v.Own))}
	for _, o := range v.Own {
		out.Own = append(out.Own, ownFrom(o))
	}
	for _, e := range v.Manual {
		out.Manual = append(out.Manual, exemptionFrom(e))
	}
	out.Hosts = make([]exemptionHostDTO, 0, len(v.Hosts))
	for _, e := range v.Hosts {
		out.Hosts = append(out.Hosts, exemptionHostFrom(e))
	}
	httpx.OK(c, out)
}

// exemptionRequest 是 POST 的请求体；多余字段 422。prefix 写网段、单个地址或域名：写域名时登记成按域名的豁免，
// 响应是 exemptionHostDTO（有 hostname 字段），否则是 exemptionDTO。
type exemptionRequest struct {
	Prefix    string     `json:"prefix"`
	Note      string     `json:"note"`
	ExpiresAt *time.Time `json:"expires_at"`
}

func (h *Handler) createDefenseExemption(c *gin.Context) {
	var req exemptionRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	in := service.DefenseExemptionInput{Prefix: req.Prefix, Note: req.Note, ExpiresAt: req.ExpiresAt}
	if service.LooksLikeExemptionHost(req.Prefix) {
		e, err := h.svc.CreateExemptionHost(c.Request.Context(), in)
		if err != nil {
			httpx.Fail(c, err)
			return
		}
		httpx.Created(c, exemptionHostFrom(e))
		return
	}
	e, err := h.svc.CreateExemption(c.Request.Context(), in)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, exemptionFrom(e))
}

// exemptionDeleteRequest 是删豁免的请求体：只带原因。
type exemptionDeleteRequest struct {
	Note string `json:"note"`
}

func (h *Handler) deleteDefenseExemption(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req exemptionDeleteRequest
	if c.Request.ContentLength != 0 {
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if err := h.svc.DeleteExemption(c.Request.Context(), id, req.Note); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}

// ownRequest 是标记「自己的机器」的请求体；多余字段 400（BindJSON）。
type ownRequest struct {
	Prefix string `json:"prefix"`
	Note   string `json:"note"`
}

func (h *Handler) createDefenseOwn(c *gin.Context) {
	var req ownRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	o, err := h.svc.CreateOwnSource(c.Request.Context(), req.Prefix, req.Note)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.Created(c, ownFrom(o))
}

func (h *Handler) deleteDefenseOwn(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.New(errs.NotFound))
		return
	}
	var req exemptionDeleteRequest
	if c.Request.ContentLength != 0 {
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
	}
	if err := h.svc.DeleteOwnSource(c.Request.Context(), id, req.Note); err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.NoContent(c)
}
