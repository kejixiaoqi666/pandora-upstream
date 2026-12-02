package handler

import (
	"context"
	"net/http"
	"testing"

	"github.com/aegispanel/aegis/internal/module/identity/service"
)

type traceClientsFake struct {
	traceFake
}

func (f *traceClientsFake) TraceClients(_ context.Context, window string) (service.TraceClientReport, error) {
	f.window = window
	return service.TraceClientReport{
		Window: window, Since: traceAt,
		Families: []service.TraceFetchClient{{Key: "clash_meta", Fetches: 9, Failures: 1, IPs: 3, Accounts: 2}},
		Results:  []service.TraceFetchClient{},
		Kinds:    []service.TraceFetchClient{{Key: "reseller", Fetches: 4, IPs: 2, Accounts: 1}},
	}, nil
}

// 客户端排行：两张表都恒为数组（空也是 []），每行五个键。
func TestTraceClientsShape(t *testing.T) {
	f := &traceClientsFake{}
	e, _ := opsEngine(f)
	w := do(e, http.MethodGet, "/v1/trace/clients?window=7d", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if f.window != "7d" {
		t.Fatalf("window %q", f.window)
	}
	got := decodeMap(t, w.Body.Bytes())
	assertKeys(t, got, "families", "kinds", "results", "since", "window")
	fam, _ := got["families"].([]any)
	if len(fam) != 1 {
		t.Fatalf("families %v", got["families"])
	}
	assertKeys(t, fam[0].(map[string]any), "accounts", "failures", "fetches", "ips", "key")
	if res, ok := got["results"].([]any); !ok || len(res) != 0 {
		t.Fatalf("results 应是空数组：%v", got["results"])
	}
}
