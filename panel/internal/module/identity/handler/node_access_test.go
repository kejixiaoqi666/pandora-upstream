package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/identity/service"
)

func (f *opsFake) UserAuditHits(_ context.Context, _ uuid.UUID, days int) ([]service.AuditHitDay, error) {
	return []service.AuditHitDay{{Day: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), Name: "BT", Hits: int64(days)}}, nil
}

func (f *opsFake) UserNodeAccess(_ context.Context, id uuid.UUID, q service.NodeAccessQuery) (service.NodeAccessPage, error) {
	f.lastProfile = id
	f.lastNodeAcc = q
	day := time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)
	return service.NodeAccessPage{
		From: day, To: day, Total: 1,
		Items: []service.NodeAccessItem{{
			ServerID: uuid.New(), Day: day, SrcMasked: "203.0.*.*", Token: "tok", Geo: "测试", NetworkKind: "datacenter",
			Inbound: "in-1", Dst: "example.com", Port: 443, Network: "tcp", Conns: 3, Fail: 1, FirstAt: day, LastAt: day,
		}},
		Gaps: []service.NodeAccessGap{{ServerID: uuid.New(), Day: day, Reason: "queue_full", Windows: 1, Lost: 4}},
	}, nil
}

func TestNodeAccessShapeAndQuery(t *testing.T) {
	f := &opsFake{}
	e, _ := opsEngine(f)
	w := do(e, http.MethodGet, "/v1/users/"+opsProfileID.String()+"/node-access?from=2026-11-01&to=2026-11-03&src=203.0.113.9&dst=example&limit=20&offset=40", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	q := f.lastNodeAcc
	if f.lastProfile != opsProfileID || q.Src != "203.0.113.9" || q.Dst != "example" || q.Limit != 20 || q.Offset != 40 ||
		q.From.Format(time.DateOnly) != "2026-11-01" || q.To.Format(time.DateOnly) != "2026-11-03" {
		t.Fatalf("查询参数没传到 service：%+v", q)
	}
	got := decodeMap(t, w.Body.Bytes())
	assertKeys(t, got, "from", "gaps", "items", "to", "total")
	it, _ := got["items"].([]any)[0].(map[string]any)
	assertKeys(t, it, "conns", "day", "dst", "fail", "first_at", "geo", "active", "inbound", "last_at", "network", "network_kind", "port", "reveal", "server_id", "src_masked")
	if _, leaked := it["src"]; leaked {
		t.Fatal("响应里不能有明文来源 IP")
	}
	gap, _ := got["gaps"].([]any)[0].(map[string]any)
	assertKeys(t, gap, "day", "lost", "reason", "server_id", "windows")

	for _, bad := range []string{"/v1/users/not-a-uuid/node-access", "/v1/users/" + opsProfileID.String() + "/node-access?from=2026-13-01"} {
		w = do(e, http.MethodGet, bad, "")
		if w.Code != http.StatusNotFound && w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status %d", bad, w.Code)
		}
	}
}
