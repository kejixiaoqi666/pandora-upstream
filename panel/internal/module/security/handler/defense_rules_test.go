package handler

// 防御规则接口的 handler 测试：不连库，测登录、请求体严格性、校验与 DTO 形状（对照前端 schemas）。

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestDefenseRulesRoutesRequireLogin(t *testing.T) {
	e := newDefenseEngine(false)
	for _, r := range [][2]string{
		{http.MethodGet, "/v1/node-defense/rules"},
		{http.MethodPost, "/v1/node-defense/rules"},
		{http.MethodPost, "/v1/node-defense/rules/1/confirm"},
		{http.MethodDelete, "/v1/node-defense/rules/1"},
		{http.MethodPut, "/v1/node-defense/policy"},
		{http.MethodGet, "/v1/node-defense/groups"},
		{http.MethodPut, "/v1/node-defense/groups"},
		{http.MethodDelete, "/v1/node-defense/groups/00000000-0000-0000-0000-000000000001"},
	} {
		poolExpectErr(t, doPool(e, r[0], r[1], `{}`), errs.Unauthorized, "")
	}
}

func TestDefenseRuleCreateRejectsBadBodyAndFields(t *testing.T) {
	e := newDefenseEngine(true)
	post := func(body string) *httptest.ResponseRecorder {
		return doPool(e, http.MethodPost, "/v1/node-defense/rules", body)
	}
	poolExpectErr(t, post(`{"prefix":"203.0.113.9","level":4,"ttl_seconds":600,"bogus":1}`), errs.BadRequest, "")
	poolExpectErr(t, post(`not json`), errs.BadRequest, "")
	poolExpectErr(t, post(`{"prefix":"203.0.113.9","level":"4"}`), errs.BadRequest, "")
	// 校验都在碰库前，按字段指出
	poolExpectErr(t, post(`{}`), errs.ValidationFailed, "prefix")
	poolExpectErr(t, post(`{"prefix":"10.1.2.3","level":4,"ttl_seconds":600}`), errs.ValidationFailed, "prefix")
	poolExpectErr(t, post(`{"prefix":"203.0.0.0/8","level":4,"ttl_seconds":600}`), errs.ValidationFailed, "prefix")
	poolExpectErr(t, post(`{"prefix":"203.0.113.9","level":3,"ttl_seconds":600}`), errs.ValidationFailed, "level")
	poolExpectErr(t, post(`{"prefix":"203.0.113.9","level":4,"ttl_seconds":90000}`), errs.ValidationFailed, "ttl")
	// 原因选填（11-10 起），只拦超长
	poolExpectErr(t, post(`{"prefix":"203.0.113.9","level":4,"ttl_seconds":600,"note":"`+strings.Repeat("改", 201)+`"}`), errs.ValidationFailed, "note")
	poolExpectErr(t, post(`{"prefix":"203.0.113.9","level":5,"ttl_seconds":600}`), errs.ValidationFailed, "ttl")
	poolExpectErr(t, post(`{"prefix":"203.0.113.9","level":4,"ttl_seconds":-1}`), errs.ValidationFailed, "ttl")
	poolExpectErr(t, post(`{"prefix":"203.0.113.9","level":4,"ttl_seconds":9223372036854775807}`), errs.ValidationFailed, "ttl")
}

func TestDefenseRuleIDAndPolicyValidation(t *testing.T) {
	e := newDefenseEngine(true)
	poolExpectErr(t, doPool(e, http.MethodDelete, "/v1/node-defense/rules/abc", ""), errs.NotFound, "")
	poolExpectErr(t, doPool(e, http.MethodDelete, "/v1/node-defense/rules/0", ""), errs.NotFound, "")
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/rules/-3/confirm", `{}`), errs.NotFound, "")
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/rules/3/confirm", `{"bogus":1}`), errs.BadRequest, "")
	// 确认与撤销的原因选填（11-10 起）：超长是 422 指到 note（不是 400），一行都不碰库
	long := strings.Repeat("改", 201)
	poolExpectErr(t, doPool(e, http.MethodPost, "/v1/node-defense/rules/3/confirm", `{"note":"`+long+`"}`), errs.ValidationFailed, "note")
	poolExpectErr(t, doPool(e, http.MethodDelete, "/v1/node-defense/rules/3", `{"note":"`+long+`"}`), errs.ValidationFailed, "note")
	poolExpectErr(t, doPool(e, http.MethodPut, "/v1/node-defense/policy", `{"mode":"enforce","note":"x","bogus":1}`), errs.BadRequest, "")
	poolExpectErr(t, doPool(e, http.MethodPut, "/v1/node-defense/policy", `{"mode":"bogus","note":"x"}`), errs.ValidationFailed, "mode")
	poolExpectErr(t, doPool(e, http.MethodPut, "/v1/node-defense/policy", `{"mode":"off","note":"`+long+`"}`), errs.ValidationFailed, "note")
	// 策略键：只认 cn_datacenter / greylist；两种键的 mode / note 校验一样在碰库前
	put := func(body string) *httptest.ResponseRecorder {
		return doPool(e, http.MethodPut, "/v1/node-defense/policy", body)
	}
	poolExpectErr(t, put(`{"key":"nope","mode":"monitor","note":"x"}`), errs.ValidationFailed, "key")
	poolExpectErr(t, put(`{"key":"greylist","mode":"bogus","note":"x"}`), errs.ValidationFailed, "mode")
	poolExpectErr(t, put(`{"key":"greylist","mode":"monitor","note":"`+long+`"}`), errs.ValidationFailed, "note")
	poolExpectErr(t, put(`{"key":"cn_datacenter","mode":"bogus","note":"x"}`), errs.ValidationFailed, "mode")
}

func TestDefenseRulesOverviewShape(t *testing.T) {
	at := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	empty := jsonMap(t, rulesOverviewFrom(service.RulesOverview{}))
	poolExpectKeys(t, poolSortedKeys(empty), "signer_ready", "bundle", "policy", "greylist", "pending", "rules", "nodes")
	if empty["bundle"] != nil {
		t.Fatalf("还没签发过 bundle 应为 null：%v", empty["bundle"])
	}
	for _, k := range []string{"rules", "nodes"} {
		if arr, ok := empty[k].([]any); !ok || len(arr) != 0 {
			t.Fatalf("%s 没有数据时应是 []：%v", k, empty[k])
		}
	}
	if gr, ok := empty["policy"].(map[string]any)["gate_reasons"].([]any); !ok || len(gr) != 0 {
		t.Fatal("gate_reasons 应是 []")
	}
	eg := empty["greylist"].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(eg), "mode", "revision", "note", "updated_at", "rules", "lists", "crowdsec")
	if arr, ok := eg["lists"].([]any); !ok || len(arr) != 0 || eg["mode"] != "off" || eg["rules"].(float64) != 0 {
		t.Fatalf("灰名单没有数据时 lists 应是 []、模式 off、条数 0：%v", eg)
	}
	poolExpectKeys(t, poolSortedKeys(eg["crowdsec"].(map[string]any)), "configured", "entries", "dropped", "synced_at", "last_error")

	exp := at.Add(time.Hour)
	local := at.In(time.FixedZone("UTC+8", 8*3600)) // 非 UTC 的时间也要输出成 Z 结尾
	full := jsonMap(t, rulesOverviewFrom(service.RulesOverview{
		SignerReady: true, Pending: 1,
		Bundle: &service.DefenseBundleInfo{Seq: 3, KeyID: "0123456789abcdef", IssuedAt: at, Rules: 7, Manual: 1, Auto: 1, Policy: 3, Skipped: 1, PolicyMode: "monitor", Notes: []string{"x"}},
		Greylist: service.GreylistStatus{
			Policy:             service.DefensePolicy{Key: "greylist", Mode: "monitor", Revision: 4, Note: "先观察", UpdatedAt: at},
			Lists:              []service.IPListStatusView{{Name: "grey_scanners", Loaded: true, Rows4: 30, FetchedAt: &at, LastError: "boom", Failures: 2, Stale: true}},
			CrowdSecConfigured: true, CrowdSecEntries: 12, CrowdSecDropped: 1, CrowdSecSyncedAt: &local, CrowdSecLastError: "LAPI 返回 500",
		},
		Policy: service.DefensePolicy{Key: "cn_datacenter", Mode: "monitor", Revision: 2, Note: "n", UpdatedAt: at}, IntelLoaded: true, GateOK: false, GateReasons: []string{"观察不满 30 天"},
		Rules: []service.DefenseRule{{ID: 9, Prefix: netip.MustParsePrefix("203.0.113.9/32"), Level: 4, Reason: 2, Origin: "auto", Status: "active", Strikes: 2,
			TTL: time.Hour, CreatedAt: at, ExpiresAt: exp, Evidence: []service.RuleEvidence{{Code: "score", Points: 90, Detail: "severe"}}}},
		Nodes: []service.RulesNode{{ServerID: "s1", Name: "hk", ReportedAt: at, RulesSeq: 3, RulesActive: 5, GreyApplied: 3, WouldGrey: 9}},
	}))
	b := full["bundle"].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(b), "seq", "key_id", "issued_at", "rules", "manual", "auto", "policy", "skipped", "policy_mode", "notes")
	poolExpectKeys(t, poolSortedKeys(full["policy"].(map[string]any)), "key", "mode", "revision", "note", "updated_at", "intel_loaded", "gate_ok", "gate_reasons", "risk_level")
	r := full["rules"].([]any)[0].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(r), "id", "prefix", "level", "reason", "origin", "status", "note", "evidence", "strikes", "ttl_seconds", "permanent",
		"created_at", "expires_at", "activated_at", "confirmed_at", "revoked_at")
	if r["prefix"] != "203.0.113.9/32" || r["ttl_seconds"].(float64) != 3600 || r["expires_at"] != "2026-10-12T09:00:00Z" || r["activated_at"] != nil {
		t.Fatalf("规则 %v", r)
	}
	if ev := r["evidence"].([]any); len(ev) != 1 || ev[0].(map[string]any)["code"] != "score" {
		t.Fatalf("证据 %v", r["evidence"])
	}
	// 没有证据时是 []，不是 null
	none := jsonMap(t, ruleFrom(service.DefenseRule{Prefix: netip.MustParsePrefix("203.0.113.9/32")}))
	if arr, ok := none["evidence"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("evidence 没有时应是 []：%v", none["evidence"])
	}
	n := full["nodes"].([]any)[0].(map[string]any)
	if n["grey_applied"].(float64) != 3 || n["would_grey"].(float64) != 9 {
		t.Fatalf("节点灰名单计数 %v", n)
	}
	poolExpectKeys(t, poolSortedKeys(n), "server_id", "name", "reported_at", "rules_seq", "rules_active", "rules_rejected", "breaker_trips", "rule_drops", "would_rule_drop", "grey_applied", "would_grey")

	g := full["greylist"].(map[string]any)
	if g["mode"] != "monitor" || g["revision"].(float64) != 4 || g["note"] != "先观察" || g["updated_at"] != "2026-10-12T08:00:00Z" || g["rules"].(float64) != 2 {
		t.Fatalf("灰名单策略 %v（条数 = 总数 7 - 手工 1 - 自动 1 - 策略 3 = 2）", g)
	}
	l := g["lists"].([]any)[0].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(l), "name", "loaded", "rows4", "rows6", "fetched_at", "last_success_at", "last_error", "last_error_at", "failures", "fell_back", "stale")
	if l["name"] != "grey_scanners" || l["rows4"].(float64) != 30 || l["failures"].(float64) != 2 || l["stale"] != true || l["last_success_at"] != nil || l["fetched_at"] != "2026-10-12T08:00:00Z" {
		t.Fatalf("名单 %v", l)
	}
	cs := g["crowdsec"].(map[string]any)
	if cs["configured"] != true || cs["entries"].(float64) != 12 || cs["dropped"].(float64) != 1 || cs["synced_at"] != "2026-10-12T08:00:00Z" || cs["last_error"] != "LAPI 返回 500" {
		t.Fatalf("CrowdSec %v", cs)
	}
	// 总数小于各项之和时不出负数
	odd := jsonMap(t, rulesOverviewFrom(service.RulesOverview{Bundle: &service.DefenseBundleInfo{Rules: 1, Manual: 3}}))
	if odd["greylist"].(map[string]any)["rules"].(float64) != 0 {
		t.Fatalf("条数不该为负：%v", odd["greylist"])
	}
}

// 池覆盖：池 ID 非法在碰库前就 404 / 422；DTO 形状对照前端 defense/schemas.ts 的 groupSchema。
func TestDefenseGroupValidationAndShape(t *testing.T) {
	e := newDefenseEngine(true)
	poolExpectErr(t, doPool(e, http.MethodPut, "/v1/node-defense/groups", `{"pool_id":"not-a-uuid","mode":"monitor","note":"x"}`), errs.ValidationFailed, "pool_id")
	poolExpectErr(t, doPool(e, http.MethodPut, "/v1/node-defense/groups", `{"pool_id":"00000000-0000-0000-0000-000000000001","mode":"monitor","note":"x","bogus":1}`), errs.BadRequest, "")
	poolExpectErr(t, doPool(e, http.MethodDelete, "/v1/node-defense/groups/not-a-uuid", `{"note":"x"}`), errs.NotFound, "")

	at := time.Date(2026, 10, 12, 8, 0, 0, 0, time.UTC)
	keys, m := poolJSONKeys(t, defenseGroupFrom(service.DefenseGroupSettings{
		PoolID: uuid.MustParse("00000000-0000-0000-0000-000000000001"), PoolName: "灰度池",
		Mode: "monitor", Level2: "monitor", Level3: "off", Level4: "monitor", Level5: "monitor",
		Revision: 3, Note: "先观察", UpdatedAt: at, Disabled: true,
	}))
	poolExpectKeys(t, keys, "pool_id", "pool_name", "mode", "level2", "level3", "level4", "level5", "revision", "note", "updated_at", "disabled")
	if m["pool_name"] != "灰度池" || m["level3"] != "off" || m["revision"].(float64) != 3 || m["disabled"] != true || m["updated_at"] != "2026-10-12T08:00:00Z" {
		t.Fatalf("池覆盖 %v", m)
	}
}
