package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/identity/service"
)

type overseasFake struct {
	opsFake
	window string
}

func (f *overseasFake) OverseasSignups(_ context.Context, window string) (service.OverseasReport, error) {
	f.window = window
	used := int64(2 << 30)
	return service.OverseasReport{
		Window: "30d", Since: time.Date(2026, 10, 11, 0, 0, 0, 0, time.UTC), Registered: 40, Overseas: 1, SharedSkipped: 3, Unknown: 2, Converted: 1,
		Countries: []service.OverseasCountry{{Country: "美国", Accounts: 1, Converted: 1}},
		Items: []service.OverseasSignup{{
			UserID: opsProfileID, Email: "u@example.test", Status: "active", RegisteredAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
			IP: "203.0.113.1", Geo: "美国", Kind: "datacenter", SameIP: 1, TrafficUsed: &used, Converted: true,
		}},
	}, nil
}

func TestOverseasShape(t *testing.T) {
	f := &overseasFake{}
	e, _ := opsEngine(f)
	w := do(e, http.MethodGet, "/v1/risk/overseas?window=30d", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	if f.window != "30d" {
		t.Fatalf("window %q", f.window)
	}
	m := decodeMap(t, w.Body.Bytes())
	assertKeys(t, m, "window", "since", "registered", "capped", "overseas", "shared_skipped", "unknown", "converted", "countries", "items", "items_capped")
	item := m["items"].([]any)[0].(map[string]any)
	assertKeys(t, item, "user_id", "email", "status", "registered_at", "ip", "geo", "network_kind", "same_ip", "traffic_used", "converted")
	if item["traffic_used"].(float64) != float64(2<<30) || item["network_kind"] != "datacenter" {
		t.Fatalf("item %v", item)
	}
	assertKeys(t, m["countries"].([]any)[0].(map[string]any), "country", "accounts", "converted")
}
