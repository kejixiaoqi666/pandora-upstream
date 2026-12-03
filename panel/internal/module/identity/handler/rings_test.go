package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/identity/service"
)

type ringsFake struct {
	opsFake
	device service.DeviceReport
}

func (f *ringsFake) Rings(context.Context) (service.RingReport, error) {
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	return service.RingReport{
		Since: at, Total: 1, Accounts: 2, SharedSkipped: 1,
		Items: []service.Ring{{
			Size: 2, LastSeen: at,
			Members: []service.RingMember{{UserID: opsProfileID, Email: "u@example.test", Status: "active", RegisteredAt: at}},
			Links:   []service.RingLink{{Kind: service.RingLinkDeviceIP, IP: "198.51.100.2", Device: "iPhone|390x844@3|6|Asia/Shanghai", Accounts: 2}},
		}},
	}, nil
}

func (f *ringsFake) ReportDevice(_ context.Context, in service.DeviceReport) error {
	f.device = in
	return nil
}

func TestRingsShape(t *testing.T) {
	e, _ := opsEngine(&ringsFake{})
	w := do(e, http.MethodGet, "/v1/risk/rings", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	m := decodeMap(t, w.Body.Bytes())
	assertKeys(t, m, "since", "total", "accounts", "shared_skipped", "capped", "rings")
	ring := m["rings"].([]any)[0].(map[string]any)
	assertKeys(t, ring, "size", "last_seen", "members", "links")
	assertKeys(t, ring["members"].([]any)[0].(map[string]any), "user_id", "email", "status", "registered_at")
	assertKeys(t, ring["links"].([]any)[0].(map[string]any), "kind", "ip", "device", "accounts")
}

func TestReportDevice(t *testing.T) {
	f := &ringsFake{}
	e := newEngine(f, false, nil)
	w := do(e, http.MethodPost, "/v1/me/device", `{"platform":"Win32","screen":"1920x1080","cores":8,"timezone":"Asia/Shanghai"}`)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	if f.device != (service.DeviceReport{Platform: "Win32", Screen: "1920x1080", Cores: 8, Timezone: "Asia/Shanghai"}) {
		t.Fatalf("device %+v", f.device)
	}
	if w := do(e, http.MethodPost, "/v1/me/device", `{"platform":"x","extra":1}`); w.Code != http.StatusUnprocessableEntity && w.Code != http.StatusBadRequest {
		t.Fatalf("多余字段 status %d", w.Code)
	}
}
