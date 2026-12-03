package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/identity/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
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

// 设备特征上报缺省关（新装时迁移 00209 把 security.device_probe 种成关闭）：开关关着时请求到不了 service，什么都不落库。
// 这里钉两件事：这条路由挂的就是 settings 里的那个开关码；开关拒绝时 service 没被调到。
func TestReportDeviceGatedBySwitch(t *testing.T) {
	if SwitchDeviceProbe != settingssvc.SwitchSecurityDeviceProbe {
		t.Fatalf("开关码对不上：handler %q，settings %q", SwitchDeviceProbe, settingssvc.SwitchSecurityDeviceProbe)
	}
	gin.SetMode(gin.TestMode)
	body := `{"platform":"Win32","screen":"1920x1080","cores":8,"timezone":"Asia/Shanghai"}`
	pass := func(c *gin.Context) { c.Next() }
	for _, on := range []bool{false, true} {
		f := &ringsFake{}
		var asked []string
		e := gin.New()
		e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
		New(f, nil, 0).RegisterPublic(e.Group("/v1"), route.Kit{
			RequireAuth: pass,
			Idempotency: func(string) gin.HandlerFunc { return pass },
			Switch: func(code string) gin.HandlerFunc {
				if code != SwitchDeviceProbe {
					return pass
				}
				return func(c *gin.Context) {
					asked = append(asked, code)
					if !on {
						httpx.Fail(c, errs.New(errs.Unavailable))
						return
					}
					c.Next()
				}
			},
		})
		w := do(e, http.MethodPost, "/v1/me/device", body)
		if len(asked) != 1 {
			t.Fatalf("开关 %v：/v1/me/device 该过一次 security.device_probe，实际 %v", on, asked)
		}
		if !on && (w.Code != http.StatusServiceUnavailable || f.device != (service.DeviceReport{})) {
			t.Fatalf("开关关着：status %d，service 收到 %+v；应回 503 且不调 service", w.Code, f.device)
		}
		if on && (w.Code != http.StatusNoContent || f.device.Platform != "Win32") {
			t.Fatalf("开关开着：status %d，service 收到 %+v", w.Code, f.device)
		}
	}
}
