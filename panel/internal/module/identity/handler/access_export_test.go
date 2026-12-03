package handler

import (
	"context"
	"encoding/csv"
	"net/http"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/module/identity/service"
)

// accessExportFake 让导出复用 opsFake 的访问明细三行。
type accessExportFake struct{ opsFake }

func (f *accessExportFake) ExportAccessLog(ctx context.Context, q service.AccessLogQuery) ([]service.AccessItem, error) {
	return f.AccessLog(ctx, q)
}

func TestAccessExportCSV(t *testing.T) {
	f := &accessExportFake{}
	e, _ := opsEngine(f)
	w := do(e, http.MethodGet, "/v1/access-log/export?category=login&ip=203.0.113.20&user=u@example.test", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("Content-Type"), "text/csv") || !strings.Contains(w.Header().Get("Content-Disposition"), "access-log.csv") {
		t.Fatalf("头 %v", w.Header())
	}
	raw := w.Body.Bytes()
	if len(raw) < 3 || raw[0] != 0xEF {
		t.Fatal("缺 BOM")
	}
	recs, err := csv.NewReader(strings.NewReader(string(raw[3:]))).ReadAll()
	if err != nil || len(recs) != 4 {
		t.Fatalf("csv %v %d", err, len(recs))
	}
	if strings.Join(recs[0], ",") != "时间（UTC）,分类,动作,结果,来源 IP,归属地,网络类型,账号,账号 ID,被试账号,客户端" {
		t.Fatalf("表头 %v", recs[0])
	}
	if recs[1][0] != "2026-08-01 09:00:00" || recs[1][4] != "203.0.113.20" || recs[1][8] != opsProfileID.String() {
		t.Fatalf("行1 %v", recs[1])
	}
	if recs[3][9] != "u@example.test" || recs[3][8] != "" {
		t.Fatalf("行3 %v", recs[3])
	}
	q := f.lastAccess
	if q.Category != "login" || q.IP != "203.0.113.20" || q.User != "u@example.test" {
		t.Fatalf("筛选没传到 %+v", q)
	}
}

func TestAccessExportBadFilter(t *testing.T) {
	e, _ := opsEngine(&accessExportFake{})
	w := do(e, http.MethodGet, "/v1/access-log/export?ip="+strings.Repeat("1", 201), "")
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d", w.Code)
	}
}
