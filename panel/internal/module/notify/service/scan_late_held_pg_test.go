package service

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func lateHeldRows(t *testing.T, e *pgEnv) []deliveryRow {
	t.Helper()
	var out []deliveryRow
	for _, row := range tgdRows(t, e, ChannelTelegram) {
		if row.TemplateCode == TemplateAdminLateHeld {
			out = append(out, row)
		}
	}
	return out
}

// 到账满 5 分钟还挂着的案只给管理员群组写提醒（邮箱打码、原因写中文）；不满 5 分钟的这一轮不提醒、游标不越过它，
// 满了下一轮补上；同一案不重复。条目的 Vars 是 nil（只写管理员提醒），整轮 Scan 走完不崩。
func TestScanLateHeldAdminOnly(t *testing.T) {
	e := newPG(t)
	dir, _, subs := e.usePorts()
	uid := e.insertTestUser(t, dir)
	withAdminChat(e)

	old := uuid.MustParse("018f0000-0000-7000-8000-000000000701")
	fresh := uuid.MustParse("018f0000-0000-7000-8000-000000000702")
	oldAt := scanFixedNow().Add(-20 * time.Minute)
	freshAt := scanFixedNow().Add(-2 * time.Minute)
	subs.held = []paymentsvc.LateHeldNotice{
		{CaseID: old, UserID: uid, OrderNo: "PD20261218701", CaseKind: "excess_capture", Amount: decimal.RequireFromString("30"), ReceivedAt: oldAt},
		{CaseID: fresh, UserID: uid, OrderNo: "PD20261218702", CaseKind: "released_order", Amount: decimal.RequireFromString("9.9"), ReceivedAt: freshAt},
	}
	e.svc.now = scanFixedNow

	if n, err := e.svc.Scan(e.ctx); err != nil || n != 1 {
		t.Fatalf("scan n=%d err=%v，应只写满 5 分钟的那一案", n, err)
	}
	rows := lateHeldRows(t, e)
	if len(rows) != 1 {
		t.Fatalf("应只有 1 条提醒，实际 %d", len(rows))
	}
	if got := noticeCountInbox(t, e, uid); got != 0 {
		t.Fatalf("不该给用户写站内信，实际 %d 条", got)
	}
	var raw struct{ PayloadEnc []byte }
	id := uuid.MustParse(rows[0].ID)
	if err := e.scan(e.ctx, &raw, `SELECT payload_enc FROM notification_deliveries WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	p := noticeOpenPayload(t, e, model.Delivery{ID: id, PayloadEnc: raw.PayloadEnc})
	if p.Vars["order_no"] != "PD20261218701" || p.Vars["amount"] != "30.00 元" || p.Vars["kind"] != "超额扣款" ||
		p.Vars["email"] != maskEmail(dir.emails[uid]) || p.Vars["email"] == dir.emails[uid] {
		t.Fatalf("提醒变量不对（邮箱应打码）：%v", p.Vars)
	}
	var cur time.Time
	if err := e.scan(e.ctx, &cur, `SELECT last_at FROM notify_scan_cursors WHERE name = 'late_held'`); err != nil || !cur.Equal(oldAt) {
		t.Fatalf("游标应停在满 5 分钟的那一案 %v，实际 %v err %v", oldAt, cur, err)
	}

	// 5 分钟后第二案也满了：补上；再扫一轮不重复
	e.svc.now = func() time.Time { return scanFixedNow().Add(5 * time.Minute) }
	if _, err := e.svc.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if rows := lateHeldRows(t, e); len(rows) != 2 {
		t.Fatalf("第二案满 5 分钟后应补写（共 2 条），实际 %d", len(rows))
	}
	if _, err := e.svc.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if rows := lateHeldRows(t, e); len(rows) != 2 {
		t.Fatalf("再扫一轮不应重复，实际 %d", len(rows))
	}
}

// 没配管理员群组时什么都不写，游标照样推进（事后再配不补发）。
func TestScanLateHeldWithoutAdminChat(t *testing.T) {
	e := newPG(t)
	dir, _, subs := e.usePorts()
	uid := e.insertTestUser(t, dir)

	at := scanFixedNow().Add(-10 * time.Minute)
	subs.held = []paymentsvc.LateHeldNotice{
		{CaseID: uuid.MustParse("018f0000-0000-7000-8000-000000000703"), UserID: uid, OrderNo: "PD20261218703",
			CaseKind: "released_order", Amount: decimal.RequireFromString("12"), ReceivedAt: at},
	}
	e.svc.now = scanFixedNow

	if _, err := e.svc.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if rows := lateHeldRows(t, e); len(rows) != 0 {
		t.Fatalf("没配管理员群组不应写提醒，实际 %d", len(rows))
	}
	var cur time.Time
	if err := e.scan(e.ctx, &cur, `SELECT last_at FROM notify_scan_cursors WHERE name = 'late_held'`); err != nil || !cur.Equal(at) {
		t.Fatalf("游标应推进到 %v，实际 %v err %v", at, cur, err)
	}
}

// 首轮没有案也要把起点落库：挂账案很少，游标可能长期为空；否则停机超过回看窗口后，
// 期间挂上、仍未处理的案会落在每轮重算的下界之前，永远不提醒（oracle 审查 ef8a61474 第 1 条）。
func TestScanLateHeldStartPersistsAcrossLongOutage(t *testing.T) {
	e := newPG(t)
	dir, _, subs := e.usePorts()
	uid := e.insertTestUser(t, dir)
	withAdminChat(e)
	e.svc.now = scanFixedNow

	if _, err := e.svc.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	subs.held = []paymentsvc.LateHeldNotice{
		{CaseID: uuid.MustParse("018f0000-0000-7000-8000-000000000704"), UserID: uid, OrderNo: "PD20261218704",
			CaseKind: "excess_capture", Amount: decimal.RequireFromString("8"), ReceivedAt: scanFixedNow().Add(time.Minute)},
	}
	e.svc.now = func() time.Time { return scanFixedNow().Add(3 * time.Hour) }
	for range 2 {
		if _, err := e.svc.Scan(e.ctx); err != nil {
			t.Fatal(err)
		}
	}
	if rows := lateHeldRows(t, e); len(rows) != 1 {
		t.Fatalf("停机 3 小时后仍挂着的案应补发且只发一次，实际 %d 条", len(rows))
	}
}
