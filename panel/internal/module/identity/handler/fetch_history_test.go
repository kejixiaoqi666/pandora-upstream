package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/identity/service"
)

func (f *opsFake) UserSubFetches(_ context.Context, id uuid.UUID, q service.UserFetchQuery) (service.UserFetchPage, error) {
	f.lastProfile = id
	f.lastFetchHist = q
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	n, b := 26, int64(4096)
	rid := "req-1"
	return service.UserFetchPage{
		From: day, To: day, Total: 2,
		Items: []service.UserFetchItem{
			{RequestID: &rid, IPMasked: "203.0.*.*", Reveal: "tok", UserAgent: "clash-verge/v2", Family: "clash", Result: "ok", Format: "clash-premium", At: day, NodeCount: &n, Bytes: &b, TokenPrefix: "ab12"},
			{IPMasked: "203.0.*.*", Reveal: "tok2", Family: "other", Result: "revoked", At: day, TokenPrefix: "cd34"},
		},
	}, nil
}

func TestUserSubFetchesShapeAndQuery(t *testing.T) {
	f := &opsFake{}
	e, _ := opsEngine(f)
	w := do(e, http.MethodGet, "/v1/users/"+opsProfileID.String()+"/sub-fetches?from=2026-11-01&to=2026-12-01&limit=20&offset=40", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	q := f.lastFetchHist
	if f.lastProfile != opsProfileID || q.Limit != 20 || q.Offset != 40 ||
		q.From.Format(time.DateOnly) != "2026-11-01" || q.To.Format(time.DateOnly) != "2026-12-01" {
		t.Fatalf("查询参数没传到 service：%+v", q)
	}
	got := decodeMap(t, w.Body.Bytes())
	assertKeys(t, got, "from", "items", "to", "total")
	items, _ := got["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items %d", len(items))
	}
	it, _ := items[0].(map[string]any)
	assertKeys(t, it, "at", "bytes", "family", "format", "ip_masked", "node_count", "request_id", "result", "reveal", "token_prefix", "ua")
	failed, _ := items[1].(map[string]any)
	if failed["node_count"] != nil || failed["bytes"] != nil {
		t.Fatalf("失败的拉取不该有线路数与字节数：%v", failed)
	}

	for _, bad := range []string{"/v1/users/not-a-uuid/sub-fetches", "/v1/users/" + opsProfileID.String() + "/sub-fetches?to=2026-02-30"} {
		w = do(e, http.MethodGet, bad, "")
		if w.Code != http.StatusNotFound && w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status %d", bad, w.Code)
		}
	}
}
