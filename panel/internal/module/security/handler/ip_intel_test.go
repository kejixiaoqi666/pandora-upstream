package handler

// 「IP 情报」两个只读接口的 handler 测试：不连库，只测登录、参数校验（碰库之前就 422）与 DTO 形状（对照前端 screens/ipintel/schemas.ts）。

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestIPIntelRoutesRequireLogin(t *testing.T) {
	e := newDefenseEngine(false)
	for _, p := range []string{"/v1/node-defense/ip-intel/summary", "/v1/node-defense/ip-intel/sources", "/v1/node-defense/ip-intel/top"} {
		poolExpectErr(t, doPool(e, http.MethodGet, p, ``), errs.Unauthorized, "")
	}
}

func TestIPIntelRejectsBadParams(t *testing.T) {
	e := newDefenseEngine(true)
	poolExpectErr(t, doPool(e, http.MethodGet, "/v1/node-defense/ip-intel/summary?days=14", ``), errs.ValidationFailed, "days")
	poolExpectErr(t, doPool(e, http.MethodGet, "/v1/node-defense/ip-intel/summary?days=abc", ``), errs.ValidationFailed, "days")
	poolExpectErr(t, doPool(e, http.MethodGet, "/v1/node-defense/ip-intel/top?days=14", ``), errs.ValidationFailed, "days")
	poolExpectErr(t, doPool(e, http.MethodGet, "/v1/node-defense/ip-intel/sources?status=bogus", ``), errs.ValidationFailed, "status")
	poolExpectErr(t, doPool(e, http.MethodGet, "/v1/node-defense/ip-intel/sources?sort=bogus", ``), errs.ValidationFailed, "sort")
	poolExpectErr(t, doPool(e, http.MethodGet, "/v1/node-defense/ip-intel/sources?q="+strings.Repeat("a", 101), ``), errs.ValidationFailed, "q")
}

func TestIPIntelSummaryShape(t *testing.T) {
	at := time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	keys, m := poolJSONKeys(t, ipIntelSummaryDTO{
		GeneratedAt: at, Days: 7, Trend: []ipIntelDayDTO{{Day: "2026-11-20", ByCat: map[string]int64{"scan": 1}}},
		Categories: ipIntelBuckets([]service.IPIntelBucket{{Key: "scan", N: 1}}),
	})
	poolExpectKeys(t, keys, "generated_at", "days", "cards", "trend", "categories", "durations", "kinds", "policy", "truncated")
	card := m["cards"].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(card), "active", "new_today", "new_yesterday", "repeat", "dropped", "would_drop", "longest_seconds", "pending")
}

func TestIPIntelTopShape(t *testing.T) {
	keys, m := poolJSONKeys(t, ipIntelTopDTO{ByBans: ipIntelTopEntries(nil), ByEvents: ipIntelTopEntries([]service.IPIntelTopEntry{{Prefix: "203.0.113.1/32"}})})
	poolExpectKeys(t, keys, "generated_at", "days", "by_bans", "by_events")
	entry := m["by_events"].([]any)[0].(map[string]any)
	poolExpectKeys(t, poolSortedKeys(entry), "prefix", "net", "owner", "owner_from", "bans", "events", "throttled", "servers", "last_seen", "live")
	if got := m["by_bans"].([]any); len(got) != 0 {
		t.Fatalf("空榜应是 [] 而不是 null：%v", m["by_bans"])
	}
}

func TestIPIntelSourceShape(t *testing.T) {
	keys, _ := poolJSONKeys(t, ipIntelSourceDTO{Net: classDTOFromNet(service.NetInfo{Kind: "datacenter"}), Actions: []ipIntelActionDTO{}, Daily: []int64{}})
	poolExpectKeys(t, keys, "prefix", "net", "owner", "owner_from", "status", "live_until", "category", "origin", "bans", "max_strikes",
		"set_seconds", "eff_seconds", "first_ban", "last_ban", "actions", "events", "last_seen", "servers", "daily")
}
