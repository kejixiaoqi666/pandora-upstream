package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/google/uuid"
)

func TestGatewayHistorySummaryAndAnonymousPG(t *testing.T) {
	e := newPGEnv(t)
	sealer, err := crypto.NewSealer(bytes.Repeat([]byte{0x42}, 32), 1)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.UseDefenseSealer(sealer)
	u := e.user("summary-owner@example.test")
	var rows []GatewayImportRow
	for i, ip := range []string{"198.51.100.1", "127.0.0.1", "10.0.0.1", "", "127.0.0.1", "198.51.100.2"} {
		row := GatewayImportRow{Source: "legacy", SourceID: "legacy:request:" + fmt.Sprint(i+101), Kind: "request", At: e.svc.clock().Add(-time.Hour), IP: ip, Summary: "历史记录", Evidence: json.RawMessage(`{}`)}
		if i >= 4 {
			row.UserID = &u
		}
		rows = append(rows, row)
	}
	if _, err := e.svc.ImportGatewayHistory(e.ctx, uuid.New(), rows, true); err != nil {
		t.Fatal(err)
	}
	want := GatewayHistorySummary{Total: 6, Recorded: 2, Loopback: 2, Private: 1, Unknown: 1, Linked: 2, Anonymous: 4, Accounts: 1}
	for _, tc := range []struct {
		reason string
		n      int64
	}{{"", 6}, {"all", 4}, {"loopback", 1}, {"private", 1}, {"unknown", 1}, {"identity_unknown", 1}} {
		list, err := e.svc.ListGatewayHistory(e.ctx, GatewayHistoryFilter{Anonymous: tc.reason, Limit: 1})
		if err != nil || list.Total != tc.n || list.Summary != want || len(list.Rows) != 1 {
			t.Fatalf("%s: %+v %v", tc.reason, list, err)
		}
		if tc.reason != "" && list.Rows[0].UserID != nil {
			t.Fatal("匿名筛选不能包含已关联账号")
		}
	}
	for _, f := range []GatewayHistoryFilter{{IP: "203.0.113.90", Limit: 10}, {Anonymous: "all", UserID: &u, Limit: 10}, {Offset: 99, Limit: 1}} {
		list, err := e.svc.ListGatewayHistory(e.ctx, f)
		if err != nil || len(list.Rows) != 0 || list.Summary != want {
			t.Fatalf("空页仍需全档汇总: %+v %v", list, err)
		}
	}
	if _, err := e.svc.ListGatewayHistory(e.ctx, GatewayHistoryFilter{Anonymous: "bogus", Limit: 10}); err == nil {
		t.Fatal("非法匿名筛选应拒绝")
	}
}

// 00156：外键是 RESTRICT。SET NULL 时外键动作会触发表上的语句级 deny_mutation，任何删用户都被拒。
func TestGatewayHistoryUserForeignKeyPG(t *testing.T) {
	e := newPGEnv(t)
	sealer, err := crypto.NewSealer(bytes.Repeat([]byte{0x42}, 32), 1)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.UseDefenseSealer(sealer)
	linked, plain := e.user("fk-linked@example.test"), e.user("fk-plain@example.test")
	row := GatewayImportRow{Source: "legacy", SourceID: "legacy:request:901", Kind: "request", At: e.svc.clock().Add(-time.Hour), UserID: &linked, IP: "198.51.100.9", Summary: "历史记录", Evidence: json.RawMessage(`{}`)}
	if _, err := e.svc.ImportGatewayHistory(e.ctx, uuid.New(), []GatewayImportRow{row}, true); err != nil {
		t.Fatal(err)
	}
	conn := testkit.DB(t).Conn(e.ctx)
	if err := conn.Exec("DELETE FROM users WHERE id = ?", plain).Error; err != nil {
		t.Fatalf("没有历史的用户应能删除: %v", err)
	}
	if err := conn.Exec("SAVEPOINT fk_restrict").Error; err != nil {
		t.Fatal(err)
	}
	err = conn.Exec("DELETE FROM users WHERE id = ?", linked).Error
	if err == nil || !strings.Contains(err.Error(), "guard_gateway_history_user_id_fkey") {
		t.Fatalf("有历史的用户应被外键拒绝: %v", err)
	}
	if err := conn.Exec("ROLLBACK TO SAVEPOINT fk_restrict").Error; err != nil {
		t.Fatal(err)
	}
}

// 直接种一条旧格式的行与固定摘要，让新版去判重，不用新版导入器生成基准行。
func TestGatewayHistoryLegacyReimportPG(t *testing.T) {
	const digest = "431f6656ef4b099e03edc38b68cb9d8feac8a3023acdc34e55ce3efd387e4684"
	e := newPGEnv(t)
	var row GatewayImportRow
	if err := json.Unmarshal([]byte(legacyGatewayJSON), &row); err != nil {
		t.Fatal(err)
	}
	e.svc.now = func() time.Time { return row.At.Add(time.Hour) }
	sealer, err := crypto.NewSealer(bytes.Repeat([]byte{0x42}, 32), 1)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.UseDefenseSealer(sealer)
	sealed, err := sealer.Seal(row.Evidence, []byte(gatewayAAD+":"+row.SourceID))
	if err != nil {
		t.Fatal(err)
	}
	batch := uuid.New()
	d := testkit.DB(t).Conn(e.ctx)
	if err := d.Exec(`INSERT INTO guard_gateway_history (source_id,batch_id,kind,at,ip,source_quality,summary,evidence,sha256)
		VALUES (?,?,?,?,?,'recorded',?,?,decode(?,'hex'))`, row.SourceID, batch, row.Kind, row.At, row.IP, row.Summary, sealed, digest).Error; err != nil {
		t.Fatal(err)
	}
	for _, apply := range []bool{false, true} {
		r, err := e.svc.ImportGatewayHistory(e.ctx, uuid.New(), []GatewayImportRow{row}, apply)
		if err != nil || r.Existing != 1 || r.Added != 0 {
			t.Fatalf("重导旧格式（apply=%t）：%+v，%v", apply, r, err)
		}
	}
	list, err := e.svc.ListGatewayHistory(e.ctx, GatewayHistoryFilter{IP: row.IP, Limit: 10})
	if err != nil || len(list.Rows) != 1 {
		t.Fatalf("回读旧归档：%d 条，%v", len(list.Rows), err)
	}
	got := list.Rows[0]
	if got.BatchID != batch || got.RequestID != nil || got.SHA256 != digest || !bytes.Equal(got.Evidence, row.Evidence) {
		t.Fatal("重导不应改变旧批次、空编号、摘要或原证据")
	}
}

func TestGatewayHistoryImportPG(t *testing.T) {
	e := newPGEnv(t)
	sealer, err := crypto.NewSealer(bytes.Repeat([]byte{0x42}, 32), 1)
	if err != nil {
		t.Fatal(err)
	}
	e.svc.UseDefenseSealer(sealer)
	user := e.user("history-owner@example.test")
	batch := uuid.New()
	row := GatewayImportRow{Source: "legacy", SourceID: "legacy:request:1", Kind: "request", At: e.svc.clock().Add(-time.Hour), UserID: &user, IP: "::ffff:127.0.0.1", Summary: "历史拉取", Evidence: json.RawMessage(`{"status":200,"action":"allow"}`)}
	upper := "018F1234-5678-7ABC-8DEF-0123456789AB"
	lower := strings.ToLower(upper)
	row.RequestID = &upper
	r, err := e.svc.ImportGatewayHistory(e.ctx, batch, []GatewayImportRow{row}, false)
	if err != nil || r.Added != 1 {
		t.Fatalf("演练: %+v %v", r, err)
	}
	list, err := e.svc.ListGatewayHistory(e.ctx, GatewayHistoryFilter{Limit: 50})
	if err == nil && (list.Summary.Total != 0 || list.Summary.Linked != 0 || list.Summary.Anonymous != 0) {
		t.Fatalf("来源汇总不对: %+v", list.Summary)
	}
	if err != nil || list.Total != 0 {
		t.Fatalf("演练不能写入: %+v %v", list, err)
	}
	r, err = e.svc.ImportGatewayHistory(e.ctx, batch, []GatewayImportRow{row}, true)
	if err != nil || r.Added != 1 {
		t.Fatalf("导入: %+v %v", r, err)
	}
	row.RequestID = &lower
	r, err = e.svc.ImportGatewayHistory(e.ctx, uuid.New(), []GatewayImportRow{row}, true)
	if err != nil || r.Added != 0 || r.Existing != 1 {
		t.Fatalf("重复: %+v %v", r, err)
	}
	changed := row
	otherID := "018f1234-5678-7abc-8def-0123456789ac"
	changed.RequestID = &otherID
	if _, err = e.svc.ImportGatewayHistory(e.ctx, uuid.New(), []GatewayImportRow{changed}, true); err == nil {
		t.Fatal("同一来源编号改请求编号不能覆盖原记录")
	}
	list, err = e.svc.ListGatewayHistory(e.ctx, GatewayHistoryFilter{UserID: &user, Limit: 50})
	if err != nil || list.Total != 1 || len(list.Rows) != 1 {
		t.Fatalf("按账号读: %+v %v", list, err)
	}
	got := list.Rows[0]
	if got.RequestID == nil || *got.RequestID != lower || got.BatchID != batch {
		t.Fatalf("重导和冲突均不能改变原批次与规范编号：%+v", got)
	}
	if got.SourceQuality != "loopback" || got.IP != "127.0.0.1" || got.Email != "history-owner@example.test" || !bytes.Equal(got.Evidence, []byte(`{"action":"allow","status":200}`)) {
		t.Fatalf("还原: %+v", got)
	}
	var stored struct{ Evidence []byte }
	if err := testkit.DB(t).Conn(e.ctx).Raw("SELECT evidence FROM guard_gateway_history WHERE source_id = ?", row.SourceID).Scan(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored.Evidence, []byte("allow")) {
		t.Fatal("证据未封存")
	}
	row.Summary = "覆盖原始证据"
	if _, err = e.svc.ImportGatewayHistory(e.ctx, batch, []GatewayImportRow{row}, true); err == nil {
		t.Fatal("不同内容不能覆盖")
	}
	n, err := e.svc.RollbackGatewayHistory(e.ctx, batch)
	if err != nil || n != 1 {
		t.Fatalf("撤回: %d %v", n, err)
	}
	list, err = e.svc.ListGatewayHistory(e.ctx, GatewayHistoryFilter{Limit: 50})
	if err != nil || list.Total != 0 {
		t.Fatalf("撤回应为空: %+v %v", list, err)
	}
}
