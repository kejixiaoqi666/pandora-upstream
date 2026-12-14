package handler

// 节点防御接口的 handler 测试：不连库，只测登录、请求体严格性、字段校验与 DTO 形状（对照前端 defense-schemas.ts）。

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/defprofile"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// newDefenseEngine 只挂防御路由；loggedIn 为假时登录中间件回 401。
func newDefenseEngine(loggedIn bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	pass := func(c *gin.Context) { c.Next() }
	auth := pass
	if !loggedIn {
		auth = func(c *gin.Context) { httpx.Fail(c, errs.New(errs.Unauthorized)) }
	}
	kit := route.Kit{
		RequireAuth: auth,
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	}
	New(service.New(nil, nil, nil), nil).registerDefense(e.Group("/v1"), kit)
	return e
}

func TestDefenseRoutesRequireLogin(t *testing.T) {
	e := newDefenseEngine(false)
	for _, r := range [][2]string{
		{http.MethodGet, "/v1/node-defense/overview"},
		{http.MethodGet, "/v1/node-defense/settings"},
		{http.MethodPut, "/v1/node-defense/settings"},
	} {
		w := doPool(e, r[0], r[1], `{}`)
		poolExpectErr(t, w, errs.Unauthorized, "")
	}
}

func TestDefenseSettingsPutRejectsBadBody(t *testing.T) {
	e := newDefenseEngine(true)

	w := doPool(e, http.MethodPut, "/v1/node-defense/settings",
		`{"mode":"enforce","level2":"enforce","level3":"monitor","level4":"monitor","level5":"monitor","bogus":1}`)
	poolExpectErr(t, w, errs.BadRequest, "")

	w = doPool(e, http.MethodPut, "/v1/node-defense/settings", `not json`)
	poolExpectErr(t, w, errs.BadRequest, "")

	// 非法取值与缺字段都在碰库前 422，并按字段指出
	w = doPool(e, http.MethodPut, "/v1/node-defense/settings",
		`{"mode":"block","level2":"enforce","level3":"monitor","level4":"monitor","level5":"monitor"}`)
	poolExpectErr(t, w, errs.ValidationFailed, "mode")

	w = doPool(e, http.MethodPut, "/v1/node-defense/settings", `{"mode":"enforce","level2":"enforce"}`)
	poolExpectErr(t, w, errs.ValidationFailed, "level3")

	// 原因选填，最多 200 字（按字符计，不按字节）
	long, _ := json.Marshal(map[string]string{
		"mode": "enforce", "level2": "enforce", "level3": "monitor", "level4": "monitor", "level5": "monitor",
		"note": strings.Repeat("改", 201),
	})
	w = doPool(e, http.MethodPut, "/v1/node-defense/settings", string(long))
	poolExpectErr(t, w, errs.ValidationFailed, "note")
}

func TestDefenseSettingsShape(t *testing.T) {
	at := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	keys, m := poolJSONKeys(t, defenseSettingsFrom(service.DefenseSettings{
		Mode: "enforce", Level2: "enforce", Level3: "monitor", Level4: "off", Level5: "monitor", Revision: 7, Note: "压测前临时降档", UpdatedAt: at,
	}))
	poolExpectKeys(t, keys, "mode", "level2", "level3", "level4", "level5", "revision", "note", "updated_at")
	if m["revision"].(float64) != 7 || m["level4"] != "off" || m["note"] != "压测前临时降档" || m["updated_at"] != "2026-10-12T08:00:00Z" {
		t.Fatalf("开关 %v", m)
	}
}

func TestDefenseOverviewEmptyShape(t *testing.T) {
	raw, err := json.Marshal(defenseOverviewFrom(service.DefenseOverviewView{WindowHours: 24}))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"scenarios", "hours", "top_sources", "inbounds", "servers", "ip_lists"} {
		arr, ok := m[k].([]any)
		if !ok || len(arr) != 0 {
			t.Fatalf("%s 没有数据时应是 []，实际 %v", k, m[k])
		}
	}
	keys := poolSortedKeys(m)
	poolExpectKeys(t, keys, "window_hours", "max_window_hours", "generated_at", "attention", "totals", "scenarios", "hours", "top_sources", "inbounds", "servers", "ip_intel", "ip_lists", "ip_intel_fetch_paused")
	if m["ip_intel"] != nil {
		t.Fatalf("数据集状态读不到时 ip_intel 应是 null：%v", m["ip_intel"])
	}
	att := m["attention"].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(att), "items", "verdicts", "pending_l5", "auto_rules_24h", "active_rules", "high_risk_open")
	for _, k := range []string{"items", "verdicts"} {
		if arr, ok := att[k].([]any); !ok || len(arr) != 0 {
			t.Fatalf("attention.%s 没有数据时应是 []，实际 %v", k, att[k])
		}
	}
}

func TestDefenseOverviewIntelAndClassShape(t *testing.T) {
	at := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	later := at.Add(time.Hour)
	v := service.DefenseOverviewView{
		WindowHours: 24, GeneratedAt: at,
		Sources: []service.DefenseSourceView{{
			Source: "203.0.113.7", Events: 9, FirstSeen: at, LastSeen: at,
			Class: ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, Domestic: true, ASN: 45102, ASName: "ALIBABA-CN-NET", Country: "CN", Evidence: []string{"asn_vendor:ALIBABA"}},
		}, {
			Source: "198.51.100.1", Events: 1, FirstSeen: at, LastSeen: at, Class: ipintel.Class{Kind: ipintel.KindUnknown},
		}},
		Intel: &service.IPIntelStatusView{Loaded: true, FetchedAt: &later, Rows4: 5, Rows6: 2, ASNs: 7, LastSuccessAt: &later, Failures: 0},
		Lists: []service.IPListStatusView{
			{Name: "list_tor_exit", Loaded: true, FetchedAt: &later, Rows4: 580, Rows6: 378, LastSuccessAt: &later},
			{Name: "list_aws", LastError: "数据源返回 HTTP 502", LastErrorAt: &later, Failures: 3, Stale: true},
		},
	}
	resp := defenseOverviewFrom(v)
	_, m := poolJSONKeys(t, resp)

	cls := m["top_sources"].([]any)[0].(map[string]any)["class"].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(cls), "kind", "confidence", "domestic", "asn", "as_name", "country", "evidence")
	if cls["kind"] != "datacenter" || cls["confidence"] != "high" || cls["domestic"] != true || cls["asn"].(float64) != 45102 {
		t.Fatalf("归类 %v", cls)
	}
	unk := m["top_sources"].([]any)[1].(map[string]any)["class"].(map[string]any)
	if ev, ok := unk["evidence"].([]any); !ok || len(ev) != 0 || unk["kind"] != "unknown" || unk["confidence"] != "" {
		t.Fatalf("unknown 的依据应是 []、置信度为空串：%v", unk)
	}

	in := m["ip_intel"].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(in), "loaded", "fetched_at", "rows4", "rows6", "asns", "last_success_at", "last_error", "last_error_at", "failures", "fell_back", "stale")
	if in["fetched_at"] != "2026-10-12T09:00:00Z" || in["last_error_at"] != nil || in["rows4"].(float64) != 5 {
		t.Fatalf("数据集状态 %v", in)
	}

	lists := m["ip_lists"].([]any)
	if len(lists) != 2 {
		t.Fatalf("名单状态 %v", lists)
	}
	tor, aws := lists[0].(map[string]any), lists[1].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(tor), "name", "loaded", "fetched_at", "rows4", "rows6", "last_success_at", "last_error", "last_error_at", "failures", "fell_back", "stale")
	if tor["name"] != "list_tor_exit" || tor["loaded"] != true || tor["rows4"].(float64) != 580 || tor["rows6"].(float64) != 378 || tor["fetched_at"] != "2026-10-12T09:00:00Z" {
		t.Fatalf("Tor 名单 %v", tor)
	}
	if aws["loaded"] != false || aws["fetched_at"] != nil || aws["failures"].(float64) != 3 || aws["stale"] != true || aws["last_error_at"] != "2026-10-12T09:00:00Z" || aws["last_error"] == "" {
		t.Fatalf("云名单 %v", aws)
	}
}

func TestDefenseOverviewShape(t *testing.T) {
	at := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	id := uuid.MustParse("0199a3b4-0000-7000-8000-000000000001")
	v := service.DefenseOverviewView{
		WindowHours: 24, GeneratedAt: at,
		Sources: []service.DefenseSourceView{
			{Source: "203.0.113.7", Events: 9, MaxLevel: 2, Scenarios: []string{"port_scan"}, Servers: 1, FirstSeen: at, LastSeen: at,
				Rule: &service.DefenseSourceRuleView{Level: 4, ExpiresAt: at.Add(time.Hour)}},
			{Source: "2001:db8:1:2::", Events: 3, MaxLevel: 1, FirstSeen: at, LastSeen: at, ObserveOnly: true},
		},
		Inbounds: []service.DefenseInboundView{{Inbound: "n1", NodeName: "日本 1", Events: 40, Sources: 3, Strangers: 2, Servers: 1, TopScenario: "auth_fail"}},
		Servers: []service.DefenseServerView{{ServerID: id, ServerName: "hk-1", ReportedAt: at, Mode: "enforce",
			EffectiveLevels: "L1:enforce,L2:enforce", AppliedRevision: 3, KernelFW: "helper_error", KernelFWScanFlags: 4}},
		Attention: service.DefenseAttention{
			Items:     []service.DefenseAttentionItem{{Key: "pending_l5", Severity: "warn", Text: "2 条", Target: "rules"}},
			Servers:   []service.DefenseVerdict{{ServerID: id, Name: "hk-1", Code: service.VerdictFWHelperError, Severity: "warn", Summary: "助手"}},
			PendingL5: 2, AutoRules24h: 1, ActiveRules: 5, HighRiskOpen: 3,
		},
	}
	resp := defenseOverviewFrom(v)
	if sv := resp.Servers[0]; sv.KernelFW != "helper_error" || sv.KernelFWScanFlags != 4 {
		t.Fatalf("内核层状态要原样带出：%+v", sv)
	}
	if resp.TopSources[0].Source != "203.0.113.7" {
		t.Fatalf("IPv4 来源 %q", resp.TopSources[0].Source)
	}
	if resp.TopSources[1].Source != "2001:db8:1:2::/64" {
		t.Fatalf("IPv6 来源要带 /64: %q", resp.TopSources[1].Source)
	}
	if resp.TopSources[1].Scenarios == nil {
		t.Fatal("scenarios 不该是 nil")
	}
	if resp.TopSources[0].Rule == nil || resp.TopSources[0].Rule.Level != 4 || resp.TopSources[1].Rule != nil {
		t.Fatalf("生效规则要带出、没有为 null：%+v %+v", resp.TopSources[0].Rule, resp.TopSources[1].Rule)
	}
	if a := resp.Attention; a.PendingL5 != 2 || a.AutoRules24h != 1 || a.ActiveRules != 5 || a.HighRiskOpen != 3 ||
		len(a.Items) != 1 || a.Items[0].Target != "rules" || len(a.Verdicts) != 1 || a.Verdicts[0].ServerID != id.String() || a.Verdicts[0].Code != "fw_helper_error" {
		t.Fatalf("结论层 %+v", a)
	}
	_, m := poolJSONKeys(t, resp)
	srv := m["servers"].([]any)[0].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(srv), "server_id", "name", "reported_at", "mode", "tripped", "tracked_sources",
		"throttled_handshakes", "refused_fallbacks", "tarpitted", "udp_observed", "would_degrade", "would_tarpit",
		"degraded_events", "panics", "dropped_buckets", "effective_levels", "applied_revision",
		"rules_seq", "rules_active", "rules_rejected", "breaker_trips", "rule_drops", "would_rule_drop",
		"kernel_fw", "kernel_fw_scan_flags", "pools", "desired_mode", "desired_levels")
	src := m["top_sources"].([]any)[0].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(src), "source", "events", "max_level", "scenarios", "servers", "first_seen", "last_seen", "observe_only", "class", "risk", "rule")
	poolExpectKeys(t, poolSortedKeys(src["rule"].(map[string]any)), "level", "expires_at", "permanent")
	if m["top_sources"].([]any)[1].(map[string]any)["rule"] != nil {
		t.Fatal("没有生效规则时 rule 应是 null")
	}
	tot := m["totals"].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(tot), "events", "sources", "authenticated_events", "authenticated_sources",
		"infrastructure_events", "infrastructure_sources", "stranger_events", "stranger_sources",
		"observe_only_events", "level1_sources", "level2_sources", "level3_sources")
	inb := m["inbounds"].([]any)[0].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(inb), "inbound", "node_name", "events", "sources", "strangers", "servers", "top_scenario")
	att := m["attention"].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(att["items"].([]any)[0].(map[string]any)), "key", "severity", "text", "target")
	poolExpectKeys(t, poolSortedKeys(att["verdicts"].([]any)[0].(map[string]any)), "server_id", "code", "severity", "summary")
}

func TestDefenseSourceRiskShape(t *testing.T) {
	at := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	resp := defenseOverviewFrom(service.DefenseOverviewView{WindowHours: 24, GeneratedAt: at, Sources: []service.DefenseSourceView{
		{Source: "203.0.113.7", FirstSeen: at, LastSeen: at, Risk: &defprofile.Result{
			Score: 72, Band: defprofile.BandHigh,
			Evidence: []defprofile.Evidence{{Code: "multi_port", Points: 35, Detail: "同一来源碰了本机多个端口"}, {Code: "panel_login", Points: -30, Detail: "1 个账号登录过"}},
		}},
		{Source: "203.0.113.8", FirstSeen: at, LastSeen: at},
		{Source: "203.0.113.9", FirstSeen: at, LastSeen: at, Risk: &defprofile.Result{Band: defprofile.BandLow}},
	}})
	_, m := poolJSONKeys(t, resp)
	rows := m["top_sources"].([]any)
	risk := rows[0].(map[string]any)["risk"].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(risk), "score", "band", "evidence")
	ev := risk["evidence"].([]any)
	if risk["score"].(float64) != 72 || risk["band"] != "high" || len(ev) != 2 {
		t.Fatalf("risk %v", risk)
	}
	poolExpectKeys(t, poolSortedKeys(ev[1].(map[string]any)), "code", "points", "detail")
	if ev[1].(map[string]any)["points"].(float64) != -30 {
		t.Fatalf("降低风险的证据 points 应为负：%v", ev[1])
	}
	if rows[1].(map[string]any)["risk"] != nil {
		t.Fatal("读不到画像时 risk 应是 null")
	}
	if arr, ok := rows[2].(map[string]any)["risk"].(map[string]any)["evidence"].([]any); !ok || len(arr) != 0 {
		t.Fatal("没有证据时 evidence 应是 []，不是 null")
	}
}
