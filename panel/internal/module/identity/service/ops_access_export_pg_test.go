package service

import (
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestPGExportAccessLog(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	u1, _, _, _, admin, actx := riskUsers(t, e, ctx, "aexp", "203.0.113.64")
	count := func() (n int64, rows int64) {
		q := `SELECT count(*), coalesce(max((data->>'rows')::int), 0) FROM audit_events WHERE action = ? AND actor_id = ?`
		if err := e.row(ctx, q, ActionAccessExported, admin).Scan(&n, &rows); err != nil {
			t.Fatal(err)
		}
		return n, rows
	}

	now := time.Now().UTC()
	fs.fetches = []FetchRecord{{UserID: &u1, Result: "ok", At: now.Add(-time.Hour)}}
	items, err := e.svc.ExportAccessLog(actx, AccessLogQuery{User: u1.String()})
	if err != nil || len(items) < 3 {
		t.Fatalf("export len=%d err=%v", len(items), err)
	}
	if n, rows := count(); n != 1 || rows != int64(len(items)) {
		t.Fatalf("审计 n=%d rows=%d want rows=%d", n, rows, len(items))
	}
	var filterUser string
	if err := e.row(ctx, `SELECT data->'filter'->>'user' FROM audit_events WHERE action = ? AND actor_id = ?`, ActionAccessExported, admin).Scan(&filterUser); err != nil || filterUser != u1.String() {
		t.Fatalf("filter.user=%q err=%v", filterUser, err)
	}

	// 按 IP 筛：审计只记打码串与 ip_hash，不出现明文 IP
	if _, err := e.svc.ExportAccessLog(actx, AccessLogQuery{IP: "203.0.113.64"}); err != nil {
		t.Fatal(err)
	}
	var data, masked, hash string
	q := `SELECT data::text, coalesce(data->'filter'->>'masked', ''), coalesce(data->'filter'->>'ip_hash', '') FROM audit_events
		WHERE action = ? AND actor_id = ? AND data->'filter'->>'ip_hash' IS NOT NULL`
	if err := e.row(ctx, q, ActionAccessExported, admin).Scan(&data, &masked, &hash); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(data, "203.0.113.64") || masked != "203.0.*.*" || hash != e.svc.traceAuditIPHash("203.0.113.64") {
		t.Fatalf("按 IP 导出的审计 data=%s", data)
	}
	if n, _ := count(); n != 2 {
		t.Fatalf("审计条数 %d", n)
	}

	// 假端口不按分页切，给超过上限的行数验证截断
	many := make([]FetchRecord, AccessExportMax+300)
	for i := range many {
		many[i] = FetchRecord{UserID: &u1, Result: "ok", At: now.Add(-time.Duration(i+2) * time.Minute)}
	}
	fs.fetches = many
	items, err = e.svc.ExportAccessLog(actx, AccessLogQuery{Category: "subscribe"})
	if err != nil || len(items) != AccessExportMax {
		t.Fatalf("上限 len=%d err=%v", len(items), err)
	}

	// 筛选不合法：不导出、不写审计
	fs.fetches = nil
	_, err = e.svc.ExportAccessLog(actx, AccessLogQuery{Category: "x"})
	if codeOf(err) != errs.ValidationFailed {
		t.Fatalf("category: %v", err)
	}
	if n, _ := count(); n != 3 {
		t.Fatalf("审计条数 %d", n)
	}
	if _, err := e.svc.ExportAccessLog(ctx, AccessLogQuery{}); err == nil {
		t.Fatal("没登录也导出了")
	}
}
