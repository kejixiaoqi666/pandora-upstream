package handler

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/report/service"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
)

func TestDiagnosticsDTO(t *testing.T) {
	d := diagnosticsFrom(service.Diagnostics{ObservedAt: time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC), Fields: []service.DiagnosticField{{Section: "node", Key: "delay", Label: "延迟", Value: "未采集", Source: "无来源", State: "unknown"}}})
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err = json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	wantKeys(t, "诊断", got, "observed_at", "fields")
	f := got["fields"].([]any)[0].(map[string]any)
	wantKeys(t, "字段", f, "section", "key", "label", "value", "unit", "source", "state")
	if f["state"] != "unknown" || f["value"] != "未采集" {
		t.Fatalf("未知值丢失：%s", raw)
	}
}
func TestDiagnosticsRequiresAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	New(&fakeSvc{}).RegisterAdmin(e.Group("/v1"), route.Kit{RequireAuth: func(c *gin.Context) { c.AbortWithStatus(http.StatusUnauthorized) }, Idempotency: func(string) gin.HandlerFunc { return pass }, Switch: func(string) gin.HandlerFunc { return pass }})
	if w := do(e, "GET", "/v1/system/diagnostics", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("未登录诊断：%d", w.Code)
	}
}
