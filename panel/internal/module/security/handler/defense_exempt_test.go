package handler

// 误判回放与基础设施豁免接口的 handler 测试：不连库，测登录、重新认证、请求体严格性、校验与 DTO 形状（对照前端 schemas）。

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

func TestDefenseExemptRoutesRequireLogin(t *testing.T) {
	e := newDefenseEngine(false)
	id := uuid.NewString()
	for _, r := range [][2]string{
		{http.MethodGet, "/v1/node-defense/replay"},
		{http.MethodGet, "/v1/node-defense/exemptions"},
		{http.MethodPost, "/v1/node-defense/exemptions"},
		{http.MethodDelete, "/v1/node-defense/exemptions/" + id},
		{http.MethodPost, "/v1/node-defense/own-sources"},
		{http.MethodDelete, "/v1/node-defense/own-sources/" + id},
	} {
		poolExpectErr(t, doPool(e, r[0], r[1], `{}`), errs.Unauthorized, "")
	}
}

// 「自己的机器」标记：多余字段 400，网段校验在碰库前（文案按标记说）
func TestDefenseOwnCreateRejectsBadBody(t *testing.T) {
	e := newDefenseEngine(true)
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/own-sources", `{"prefix":"203.0.113.0/24","expires_at":null}`), errs.BadRequest, "")
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/own-sources", `{}`), errs.ValidationFailed, "prefix")
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/own-sources", `{"prefix":"10.1.0.0/16"}`), errs.ValidationFailed, "prefix")
}

func TestDefenseExemptCreateRejectsBadBody(t *testing.T) {
	e := newDefenseEngine(true)
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/exemptions", `{"prefix":"203.0.113.0/24","bogus":1}`), errs.BadRequest, "")
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/exemptions", `not json`), errs.BadRequest, "")
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/exemptions", `{"prefix":"203.0.113.0/24","expires_at":"yesterday"}`), errs.BadRequest, "")
	// 校验都在碰库前，按字段指出
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/exemptions", `{}`), errs.ValidationFailed, "prefix")
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/exemptions", `{"prefix":"0.0.0.0/0"}`), errs.ValidationFailed, "prefix")
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/exemptions", `{"prefix":"10.1.0.0/16"}`), errs.ValidationFailed, "prefix")
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/exemptions", `{"prefix":"203.0.113.0/24","expires_at":"2001-01-01T00:00:00Z"}`), errs.ValidationFailed, "expires_at")
	// 备注选填（11-10 起），只拦超长
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/exemptions", `{"prefix":"203.0.113.0/24","note":"`+strings.Repeat("改", 201)+`"}`), errs.ValidationFailed, "note")
}

func TestDefenseExemptDeleteBadID(t *testing.T) {
	e := newDefenseEngine(true)
	poolExpectErr(t, doPool(e, http.MethodDelete, "/v1/node-defense/exemptions/not-a-uuid", ""), errs.NotFound, "")
	// 删的原因选填：超长是 422 指到 note，未知字段 400
	id := uuid.NewString()
	poolExpectErr(t, doPool(e, http.MethodDelete, "/v1/node-defense/exemptions/"+id, `{"note":"`+strings.Repeat("改", 201)+`"}`), errs.ValidationFailed, "note")
	poolExpectErr(t, doPool(e, http.MethodDelete, "/v1/node-defense/exemptions/"+id, `{"bogus":1}`), errs.BadRequest, "")
}

func jsonMap(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDefenseReplayEmptyShape(t *testing.T) {
	m := jsonMap(t, replayFrom(service.ReplayReport{}))
	poolExpectKeys(t, poolSortedKeys(m), "observed_since", "observed_days", "min_days", "domestic_total", "uncovered", "high_uncovered",
		"overseas_datacenter", "own_marked", "gate_ok", "gate_reasons", "risk_level", "sources")
	for _, k := range []string{"gate_reasons", "sources"} {
		if arr, ok := m[k].([]any); !ok || len(arr) != 0 {
			t.Fatalf("%s 没有数据时应是 []：%v", k, m[k])
		}
	}
	if m["observed_since"] != nil || m["min_days"].(float64) != service.DefenseReplayMinDays {
		t.Fatalf("observed_since 应为 null，min_days 取常量：%v", m)
	}
}

func TestDefenseReplayShape(t *testing.T) {
	at := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	m := jsonMap(t, replayFrom(service.ReplayReport{
		ObservedSince: &at, ObservedDays: 31, DomesticTotal: 2, Uncovered: 1, HighUncovered: 1, OverseasDatacenter: 3,
		GateReasons: []string{"还有会被封的国内云厂商来源没有登记豁免，需要逐个确认"},
		DomesticSources: []service.ReplaySource{
			{Source: "2001:db8::", Class: ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, Domestic: true, ASN: 45102, ASName: "ALIBABA-CN-NET", Country: "CN"},
				FirstSeen: at, LastSeen: at, Hits: 5, Blockable: true},
			{Source: "203.0.113.7", Class: ipintel.Class{Kind: ipintel.KindDatacenter, Domestic: true}, FirstSeen: at, LastSeen: at, Hits: 1,
				Exemption: service.ExemptManual, ExemptNote: "203.0.113.0/24"},
		},
	}))
	if m["observed_since"] != "2026-10-12T08:00:00Z" || m["gate_ok"] != false || m["overseas_datacenter"].(float64) != 3 {
		t.Fatalf("回放头部 %v", m)
	}
	srcs := m["sources"].([]any)
	first := srcs[0].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(first), "source", "class", "first_seen", "last_seen", "hits", "exemption", "exempt_note", "own_id", "own_note", "blockable")
	if first["own_id"] != nil {
		t.Fatalf("没标成自己的机器时 own_id 应为 null：%v", first)
	}
	if first["blockable"] != true {
		t.Fatalf("会被封：%v", first)
	}
	if second := srcs[1].(map[string]any); second["blockable"] != false {
		t.Fatalf("把握不高的不在封禁范围：%v", second)
	}
	if first["source"] != "2001:db8::/64" || first["exemption"] != "" {
		t.Fatalf("IPv6 来源应带 /64，没有豁免时是空串：%v", first)
	}
	if ev := first["class"].(map[string]any)["evidence"]; ev == nil {
		t.Fatal("evidence 不该是 null")
	}
	if second := srcs[1].(map[string]any); second["source"] != "203.0.113.7" || second["exemption"] != "manual" {
		t.Fatalf("v4 来源不加后缀：%v", second)
	}
}

func TestDefenseExemptionsShape(t *testing.T) {
	at := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	exp := at.Add(24 * time.Hour)
	id := uuid.New()
	m := jsonMap(t, exemptionFrom(service.Exemption{ID: id, Prefix: netip.MustParsePrefix("203.0.113.0/24"), Note: "探针", CreatedAt: at, ExpiresAt: &exp, Active: true}))
	poolExpectKeys(t, poolSortedKeys(m), "id", "prefix", "note", "created_at", "expires_at", "active")
	if m["id"] != id.String() || m["prefix"] != "203.0.113.0/24" || m["expires_at"] != "2026-10-13T08:00:00Z" || m["active"] != true {
		t.Fatalf("豁免 %v", m)
	}
	m = jsonMap(t, exemptionFrom(service.Exemption{ID: id, Prefix: netip.MustParsePrefix("2001:db8:1::/48"), CreatedAt: at}))
	if m["expires_at"] != nil || m["active"] != false {
		t.Fatalf("没有到期时间应为 null：%v", m)
	}
}
