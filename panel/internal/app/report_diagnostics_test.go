package app

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	reportsvc "github.com/aegispanel/aegis/internal/module/report/service"
	"github.com/aegispanel/aegis/internal/pkg/metrics"
	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
)

func TestHistogramQuantile(t *testing.T) {
	got, lower := histogramQuantile(map[float64]uint64{1: 2, 2: 4}, 4, 0.5)
	if got != 1 || lower {
		t.Fatalf("P50: %v %v", got, lower)
	}
	got, lower = histogramQuantile(map[float64]uint64{1: 2, 2: 4}, 5, 0.99)
	if got != 2 || !lower {
		t.Fatalf("尾部溢出必须标下界: %v %v", got, lower)
	}
}
func TestRuntimeDiagnosticsWhitelist(t *testing.T) {
	reg := prometheus.NewRegistry()
	h := metrics.NewHTTP(reg)
	g := prometheus.NewGauge(prometheus.GaugeOpts{Name: "private_address_metric", Help: "not allowed"})
	reg.MustRegister(g)
	g.Set(12345)
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(h.Middleware("admin"))
	e.GET("/secret/:token", func(c *gin.Context) { c.Status(200) })
	e.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/secret/private-token", nil))
	rows, err := (reportRuntime{reg: reg, started: time.Now()}).RuntimeDiagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.Key == "http_p50" {
			found = true
			if r.State != "ok" {
				t.Fatalf("已完成请求应有分位数：%+v", r)
			}
		}
		if r.Value == "12345" {
			t.Fatal("非白名单值泄露")
		}
	}
	if !found {
		t.Fatal("缺 HTTP 分位")
	}
}

func TestRuntimeDiagnosticsPoolNames(t *testing.T) {
	reg := prometheus.NewRegistry()
	for name, value := range map[string]float64{"go_sql_in_use_connections": 2, "go_sql_idle_connections": 3, "go_sql_max_open_connections": 30} {
		g := prometheus.NewGauge(prometheus.GaugeOpts{Name: name, Help: name})
		reg.MustRegister(g)
		g.Set(value)
	}
	rows, err := (reportRuntime{reg: reg, started: time.Now()}).RuntimeDiagnostics(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, r := range rows {
		values[r.Key] = r.Value
	}
	if values["db_in_use"] != "2" || values["db_idle"] != "3" || values["db_max"] != "30" {
		t.Fatalf("连接池指标错名：%v", values)
	}
}

func TestNodeSessionFieldsMeaning(t *testing.T) {
	fields := nodeSessionFields(nodesvc.SessionDiagnostics{Sessions: 2, ConfigSeq: 7, UsersSeq: 9, Features: map[string]int{"users_delta": 1}, Transports: map[string]int{nodesvc.TransportGRPC: 2}})
	got := map[string]reportsvc.DiagnosticField{}
	for _, f := range fields {
		got[f.Key] = f
	}
	if got["config_generation"].Value != "7" || got["users_generation"].Value != "9" || got["users_sync_delay"].State != "unknown" {
		t.Fatalf("%+v", got)
	}
	if got["capabilities"].Value != "users_delta 1/2" || got["traffic_last_received"].State != "unknown" {
		t.Fatal("能力覆盖或上报时间语义不符")
	}
}

func TestNodeSessionNoCapabilitiesUnknown(t *testing.T) {
	for _, f := range nodeSessionFields(nodesvc.SessionDiagnostics{}) {
		if f.Key == "capabilities" {
			if f.State != "unknown" || f.Value != "没有在线会话" {
				t.Fatalf("%+v", f)
			}
			return
		}
	}
	t.Fatal("缺能力说明")
}
