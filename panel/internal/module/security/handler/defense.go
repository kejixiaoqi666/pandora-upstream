package handler

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// registerDefense 注册节点防御层的后台只读路由（要登录；只读）。
func (h *Handler) registerDefense(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/node-defense/overview", k.RequireAuth, h.defenseOverview)
	v1.GET("/node-defense/settings", k.RequireAuth, h.defenseSettings)
	// 改开关影响全部节点，防重试。
	v1.PUT("/node-defense/settings", k.RequireAuth, k.Idempotency("node_defense_settings"), h.putDefenseSettings)
	h.registerDefenseExempt(v1, k)
	h.registerDefenseRules(v1, k)
	h.registerIPIntel(v1, k)
}

// 防御总览的响应 DTO，形状照前端 panel/frontend/src/admin/screens/defense/schemas.ts。

// defenseTotalsDTO 按来源角色分三栏：infrastructure_*（节点配置的基础设施网段，背后是别人的客户端，不算疑点）、
// authenticated_*（节点上认证成功过，多半是真用户）、stranger_*（两者都不是，排行只看它们）。events / sources 是三栏之和。
type defenseTotalsDTO struct {
	Events                int64 `json:"events"`
	Sources               int64 `json:"sources"`
	AuthenticatedEvents   int64 `json:"authenticated_events"`
	AuthenticatedSources  int64 `json:"authenticated_sources"`
	InfrastructureEvents  int64 `json:"infrastructure_events"`
	InfrastructureSources int64 `json:"infrastructure_sources"`
	StrangerEvents        int64 `json:"stranger_events"`
	StrangerSources       int64 `json:"stranger_sources"`
	ObserveOnlyEvents     int64 `json:"observe_only_events"`
	Level1Sources         int64 `json:"level1_sources"`
	Level2Sources         int64 `json:"level2_sources"`
	Level3Sources         int64 `json:"level3_sources"`
}

type defenseScenarioDTO struct {
	Code    int    `json:"code"`
	Name    string `json:"name"`
	Events  int64  `json:"events"`
	Sources int64  `json:"sources"`
}

type defenseHourDTO struct {
	Hour    time.Time `json:"hour"`
	Events  int64     `json:"events"`
	Sources int64     `json:"sources"`
}

// defenseClassDTO 是来源的网络归类：kind 为 datacenter / scanner / education / mobile / isp / private / unknown；
// confidence 在 unknown 时为空串；evidence 是稳定的短码（如 asn_vendor:ALIBABA、geo:datacenter）；asn 为 0 表示 ASN 表里没有。
type defenseClassDTO struct {
	Kind       string   `json:"kind"`
	Confidence string   `json:"confidence"`
	Domestic   bool     `json:"domestic"`
	ASN        uint32   `json:"asn"`
	ASName     string   `json:"as_name"`
	Country    string   `json:"country"`
	Evidence   []string `json:"evidence"`
}

type defenseSourceDTO struct {
	Source      string          `json:"source"`
	Events      int64           `json:"events"`
	MaxLevel    int             `json:"max_level"`
	Scenarios   []string        `json:"scenarios"`
	Servers     int64           `json:"servers"`
	FirstSeen   time.Time       `json:"first_seen"`
	LastSeen    time.Time       `json:"last_seen"`
	ObserveOnly bool            `json:"observe_only"`
	Class       defenseClassDTO `json:"class"`
	// risk 是来源画像（评分 + 证据，仅建议）；读不到时为 null。
	Risk *defenseRiskDTO `json:"risk"`
	// rule 是此刻把它封着的规则（级别 4 临时 / 5 长期，到期时间）；没有为 null。
	Rule *defenseSourceRuleDTO `json:"rule"`
}

type defenseSourceRuleDTO struct {
	Level     int       `json:"level"`
	ExpiresAt time.Time `json:"expires_at"`
	Permanent bool      `json:"permanent"`
}

// defenseInboundDTO 是「按入站」小表的一行：inbound 是节点 id 文本，node_name 节点已删时为空；strangers 是陌生来源数，
// top_scenario 是事件最多的场景名。
type defenseInboundDTO struct {
	Inbound     string `json:"inbound"`
	NodeName    string `json:"node_name"`
	Events      int64  `json:"events"`
	Sources     int64  `json:"sources"`
	Strangers   int64  `json:"strangers"`
	Servers     int64  `json:"servers"`
	TopScenario string `json:"top_scenario"`
}

// defenseAttentionItemDTO 是「需要你看的」一条：severity 为 bad / warn / info，target 为 overview / rules / settings。
type defenseAttentionItemDTO struct {
	Key      string `json:"key"`
	Severity string `json:"severity"`
	Text     string `json:"text"`
	Target   string `json:"target"`
}

// defenseVerdictDTO 是一台服务器的一句话结论；code 见 service 的 Verdict* 常量，severity 为 ok / info / warn / bad。
type defenseVerdictDTO struct {
	ServerID string `json:"server_id"`
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Summary  string `json:"summary"`
}

// defenseAttentionDTO 是结论层：items 按严重程度排好，没事为 []；verdicts 与 servers 同序。
type defenseAttentionDTO struct {
	Items        []defenseAttentionItemDTO `json:"items"`
	Verdicts     []defenseVerdictDTO       `json:"verdicts"`
	PendingL5    int                       `json:"pending_l5"`
	AutoRules24h int                       `json:"auto_rules_24h"`
	ActiveRules  int                       `json:"active_rules"`
	HighRiskOpen int                       `json:"high_risk_open"`
}

type defenseEvidenceDTO struct {
	Code   string `json:"code"`
	Points int    `json:"points"`
	Detail string `json:"detail"`
}

// defenseRiskDTO：score 0–100；band 为 low / watch / elevated / high / severe；evidence 的 points 为负表示降低风险。
type defenseRiskDTO struct {
	Score    int                  `json:"score"`
	Band     string               `json:"band"`
	Evidence []defenseEvidenceDTO `json:"evidence"`
}

// defenseIntelDTO 是 IP 情报数据集（ASN 表）的状态；还没拉到过数据时 loaded 为假，其余时间字段为 null。
type defenseIntelDTO struct {
	Loaded        bool       `json:"loaded"`
	FetchedAt     *time.Time `json:"fetched_at"`
	Rows4         int        `json:"rows4"`
	Rows6         int        `json:"rows6"`
	ASNs          int        `json:"asns"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastError     string     `json:"last_error"`
	LastErrorAt   *time.Time `json:"last_error_at"`
	Failures      int        `json:"failures"`
	FellBack      bool       `json:"fell_back"`
	Stale         bool       `json:"stale"`
}

// defenseListDTO 是一个前缀名单（Tor 出口、云厂商地址段）的状态；name 是库里的来源名（list_tor_exit、list_aws、list_gcp）。
type defenseListDTO struct {
	Name          string     `json:"name"`
	Loaded        bool       `json:"loaded"`
	FetchedAt     *time.Time `json:"fetched_at"`
	Rows4         int        `json:"rows4"`
	Rows6         int        `json:"rows6"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastError     string     `json:"last_error"`
	LastErrorAt   *time.Time `json:"last_error_at"`
	Failures      int        `json:"failures"`
	FellBack      bool       `json:"fell_back"`
	Stale         bool       `json:"stale"`
}

type defenseServerDTO struct {
	ServerID            string    `json:"server_id"`
	Name                string    `json:"name"`
	ReportedAt          time.Time `json:"reported_at"`
	Mode                string    `json:"mode"`
	Tripped             bool      `json:"tripped"`
	TrackedSources      int64     `json:"tracked_sources"`
	ThrottledHandshakes int64     `json:"throttled_handshakes"`
	RefusedFallbacks    int64     `json:"refused_fallbacks"`
	Tarpitted           int64     `json:"tarpitted"`
	UDPObserved         int64     `json:"udp_observed"`
	WouldDegrade        int64     `json:"would_degrade"`
	WouldTarpit         int64     `json:"would_tarpit"`
	DegradedEvents      int64     `json:"degraded_events"`
	Panics              int64     `json:"panics"`
	DroppedBuckets      int64     `json:"dropped_buckets"`
	EffectiveLevels     string    `json:"effective_levels"`
	AppliedRevision     int64     `json:"applied_revision"`
	RulesSeq            int64     `json:"rules_seq"`
	RulesActive         int32     `json:"rules_active"`
	RulesRejected       int64     `json:"rules_rejected"`
	BreakerTrips        int64     `json:"breaker_trips"`
	RuleDrops           int64     `json:"rule_drops"`
	WouldRuleDrop       int64     `json:"would_rule_drop"`
	// KernelFW 是内核层状态码（off / idle / ok / truncated / helper_error / no_helper / no_snapshot / unknown），空串表示节点没报（旧节点）；
	// KernelFWScanFlags 是内核层累计标记的端口扫描来源数。
	KernelFW          string `json:"kernel_fw"`
	KernelFWScanFlags int64  `json:"kernel_fw_scan_flags"`
	// Pools 是这台服务器上参与合并的权限组覆盖条数；>0 时 desired_* 是覆盖后的有效档位（不再是全局那一份）。
	Pools         int64  `json:"pools"`
	DesiredMode   string `json:"desired_mode"`
	DesiredLevels string `json:"desired_levels"`
}

// defenseOverviewResponse 是 GET /v1/node-defense/overview 的响应；列表没有数据时是 []，不是 null。
// top_sources 只含陌生来源（窗口内没认证成功过、也不是基础设施网段），按风险分降序；其余两类只以 totals 的计数出现。
type defenseOverviewResponse struct {
	WindowHours int `json:"window_hours"`
	// max_window_hours 是窗口能选的上限（小时汇总的保留天数 × 24）；前端的窗口选项不超过它。
	MaxWindowHours int                  `json:"max_window_hours"`
	GeneratedAt    time.Time            `json:"generated_at"`
	Attention      defenseAttentionDTO  `json:"attention"`
	Totals         defenseTotalsDTO     `json:"totals"`
	Scenarios      []defenseScenarioDTO `json:"scenarios"`
	Hours          []defenseHourDTO     `json:"hours"`
	TopSources     []defenseSourceDTO   `json:"top_sources"`
	Inbounds       []defenseInboundDTO  `json:"inbounds"`
	Servers        []defenseServerDTO   `json:"servers"`
	// ip_intel 是 ASN 数据集的状态；读不到时为 null（前端不显示这一块）。
	IPIntel *defenseIntelDTO `json:"ip_intel"`
	// ip_lists 是前缀名单的状态，没有数据时是 []。
	IPLists []defenseListDTO `json:"ip_lists"`
	// ip_intel_fetch_paused 为真表示外部 IP 情报下载关着：ASN 表与 Tor / 云名单不再更新（灰名单不受影响）。
	IPIntelFetchPaused bool `json:"ip_intel_fetch_paused"`
}

// defenseOverview 返回最近 hours 小时的防御总览（GET /v1/node-defense/overview?hours=，缺省 24，上限是小时汇总的保留期）。
func (h *Handler) defenseOverview(c *gin.Context) {
	hours, err := strconv.Atoi(c.Query("hours"))
	if err != nil {
		hours = 0
	}
	v, err := h.svc.DefenseOverview(c.Request.Context(), hours)
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, defenseOverviewFrom(v))
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func defenseOverviewFrom(v service.DefenseOverviewView) defenseOverviewResponse {
	out := defenseOverviewResponse{
		WindowHours:    v.WindowHours,
		MaxWindowHours: v.MaxWindowHours,
		GeneratedAt:    v.GeneratedAt.UTC(),
		Attention: defenseAttentionDTO{
			Items: make([]defenseAttentionItemDTO, 0, len(v.Attention.Items)), Verdicts: make([]defenseVerdictDTO, 0, len(v.Attention.Servers)),
			PendingL5: v.Attention.PendingL5, AutoRules24h: v.Attention.AutoRules24h, ActiveRules: v.Attention.ActiveRules, HighRiskOpen: v.Attention.HighRiskOpen,
		},
		Totals: defenseTotalsDTO{
			Events: v.Totals.Events, Sources: v.Totals.Sources,
			AuthenticatedEvents: v.Totals.AuthenticatedEvents, AuthenticatedSources: v.Totals.AuthenticatedSources,
			InfrastructureEvents: v.Totals.InfrastructureEvents, InfrastructureSources: v.Totals.InfrastructureSources,
			StrangerEvents: v.Totals.StrangerEvents, StrangerSources: v.Totals.StrangerSources,
			ObserveOnlyEvents: v.Totals.ObserveOnlyEvents,
			Level1Sources:     v.Totals.Level1, Level2Sources: v.Totals.Level2, Level3Sources: v.Totals.Level3,
		},
		Scenarios:  make([]defenseScenarioDTO, 0, len(v.Scenarios)),
		Hours:      make([]defenseHourDTO, 0, len(v.Hours)),
		TopSources: make([]defenseSourceDTO, 0, len(v.Sources)),
		Inbounds:   make([]defenseInboundDTO, 0, len(v.Inbounds)),
		Servers:    make([]defenseServerDTO, 0, len(v.Servers)),
		IPLists:    make([]defenseListDTO, 0, len(v.Lists)),

		IPIntelFetchPaused: v.IntelFetchPaused,
	}
	for _, it := range v.Attention.Items {
		out.Attention.Items = append(out.Attention.Items, defenseAttentionItemDTO{Key: it.Key, Severity: it.Severity, Text: it.Text, Target: it.Target})
	}
	for _, vd := range v.Attention.Servers {
		out.Attention.Verdicts = append(out.Attention.Verdicts, defenseVerdictDTO{ServerID: vd.ServerID.String(), Code: vd.Code, Severity: vd.Severity, Summary: vd.Summary})
	}
	for _, s := range v.Scenarios {
		out.Scenarios = append(out.Scenarios, defenseScenarioDTO{Code: s.Code, Name: s.Name, Events: s.Events, Sources: s.Sources})
	}
	for _, hr := range v.Hours {
		out.Hours = append(out.Hours, defenseHourDTO{Hour: hr.Hour.UTC(), Events: hr.Events, Sources: hr.Sources})
	}
	for _, in := range v.Inbounds {
		out.Inbounds = append(out.Inbounds, defenseInboundDTO{
			Inbound: in.Inbound, NodeName: in.NodeName, Events: in.Events, Sources: in.Sources, Strangers: in.Strangers, Servers: in.Servers, TopScenario: in.TopScenario,
		})
	}
	for _, s := range v.Sources {
		src := s.Source
		if strings.Contains(src, ":") {
			src += "/64" // IPv6 来源按 /64 前缀记（与设备键同口径）
		}
		scenarios := s.Scenarios
		if scenarios == nil {
			scenarios = []string{}
		}
		evidence := s.Class.Evidence
		if evidence == nil {
			evidence = []string{}
		}
		var risk *defenseRiskDTO
		if s.Risk != nil {
			risk = &defenseRiskDTO{Score: s.Risk.Score, Band: string(s.Risk.Band), Evidence: make([]defenseEvidenceDTO, 0, len(s.Risk.Evidence))}
			for _, e := range s.Risk.Evidence {
				risk.Evidence = append(risk.Evidence, defenseEvidenceDTO{Code: e.Code, Points: e.Points, Detail: e.Detail})
			}
		}
		var rule *defenseSourceRuleDTO
		if s.Rule != nil {
			rule = &defenseSourceRuleDTO{Level: s.Rule.Level, ExpiresAt: s.Rule.ExpiresAt.UTC(), Permanent: s.Rule.Permanent}
		}
		out.TopSources = append(out.TopSources, defenseSourceDTO{
			Source: src, Events: s.Events, MaxLevel: s.MaxLevel, Scenarios: scenarios, Servers: s.Servers,
			FirstSeen: s.FirstSeen, LastSeen: s.LastSeen, ObserveOnly: s.ObserveOnly, Risk: risk, Rule: rule,
			Class: defenseClassDTO{
				Kind: string(s.Class.Kind), Confidence: string(s.Class.Confidence), Domestic: s.Class.Domestic,
				ASN: s.Class.ASN, ASName: s.Class.ASName, Country: s.Class.Country, Evidence: evidence,
			},
		})
	}
	if in := v.Intel; in != nil {
		out.IPIntel = &defenseIntelDTO{
			Loaded: in.Loaded, FetchedAt: utcPtr(in.FetchedAt), Rows4: in.Rows4, Rows6: in.Rows6, ASNs: in.ASNs,
			LastSuccessAt: utcPtr(in.LastSuccessAt), LastError: in.LastError, LastErrorAt: utcPtr(in.LastErrorAt),
			Failures: in.Failures, FellBack: in.FellBack, Stale: in.Stale,
		}
	}
	for _, l := range v.Lists {
		out.IPLists = append(out.IPLists, defenseListDTO{
			Name: l.Name, Loaded: l.Loaded, FetchedAt: utcPtr(l.FetchedAt), Rows4: l.Rows4, Rows6: l.Rows6,
			LastSuccessAt: utcPtr(l.LastSuccessAt), LastError: l.LastError, LastErrorAt: utcPtr(l.LastErrorAt),
			Failures: l.Failures, FellBack: l.FellBack, Stale: l.Stale,
		})
	}
	for _, sv := range v.Servers {
		row := defenseServerDTO{
			ServerID: sv.ServerID.String(), Name: sv.ServerName, ReportedAt: sv.ReportedAt.UTC(), Mode: sv.Mode, Tripped: sv.Tripped,
			TrackedSources: sv.TrackedSources, ThrottledHandshakes: sv.ThrottledHandshakes, RefusedFallbacks: sv.RefusedFallbacks,
			Tarpitted: sv.Tarpitted, UDPObserved: sv.UDPObserved, WouldDegrade: sv.WouldDegrade, WouldTarpit: sv.WouldTarpit,
			DegradedEvents: sv.DegradedEvents, Panics: sv.Panics, DroppedBuckets: sv.DroppedBuckets,
			EffectiveLevels: sv.EffectiveLevels, AppliedRevision: sv.AppliedRevision,
			RulesSeq: sv.RulesSeq, RulesActive: sv.RulesActive, RulesRejected: sv.RulesRejected,
			BreakerTrips: sv.BreakerTrips, RuleDrops: sv.RuleDrops, WouldRuleDrop: sv.WouldRuleDrop,
			KernelFW: sv.KernelFW, KernelFWScanFlags: sv.KernelFWScanFlags,
			DesiredMode:   v.Settings.Mode,
			DesiredLevels: fmt.Sprintf("L2=%s,L3=%s,L4=%s,L5=%s", v.Settings.Level2, v.Settings.Level3, v.Settings.Level4, v.Settings.Level5),
		}
		if eff, ok := v.Effective[sv.ServerID]; ok {
			row.Pools = eff.Pools
			row.DesiredMode = eff.Mode
			row.DesiredLevels = fmt.Sprintf("L2=%s,L3=%s,L4=%s,L5=%s", eff.Level2, eff.Level3, eff.Level4, eff.Level5)
		}
		out.Servers = append(out.Servers, row)
	}
	return out
}

// defenseSettingsDTO 是防御开关；revision 随每次修改递增，节点回报已应用的修订号（servers[].applied_revision）；
// note 是最近一次修改的原因。
type defenseSettingsDTO struct {
	Mode      string    `json:"mode"`
	Level2    string    `json:"level2"`
	Level3    string    `json:"level3"`
	Level4    string    `json:"level4"`
	Level5    string    `json:"level5"`
	Revision  int64     `json:"revision"`
	Note      string    `json:"note"`
	UpdatedAt time.Time `json:"updated_at"`
}

// defenseSettingsRequest 是 PUT 的请求体：五项必须都给（整份替换），原因选填，多余字段 422。
type defenseSettingsRequest struct {
	Mode   string `json:"mode"`
	Level2 string `json:"level2"`
	Level3 string `json:"level3"`
	Level4 string `json:"level4"`
	Level5 string `json:"level5"`
	Note   string `json:"note"`
}

func defenseSettingsFrom(s service.DefenseSettings) defenseSettingsDTO {
	return defenseSettingsDTO{Mode: s.Mode, Level2: s.Level2, Level3: s.Level3, Level4: s.Level4, Level5: s.Level5, Revision: s.Revision, Note: s.Note, UpdatedAt: s.UpdatedAt}
}

// defenseSettings 返回当前防御开关（GET /v1/node-defense/settings）。
func (h *Handler) defenseSettings(c *gin.Context) {
	s, err := h.svc.DefenseSettings(c.Request.Context())
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, defenseSettingsFrom(s))
}

// putDefenseSettings 整份替换防御开关（PUT /v1/node-defense/settings）。
func (h *Handler) putDefenseSettings(c *gin.Context) {
	var req defenseSettingsRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		httpx.Fail(c, err)
		return
	}
	s, err := h.svc.UpdateDefenseSettings(c.Request.Context(), service.DefenseSettingsInput{
		Mode: req.Mode, Level2: req.Level2, Level3: req.Level3, Level4: req.Level4, Level5: req.Level5, Note: req.Note,
	})
	if err != nil {
		httpx.Fail(c, err)
		return
	}
	httpx.OK(c, defenseSettingsFrom(s))
}
