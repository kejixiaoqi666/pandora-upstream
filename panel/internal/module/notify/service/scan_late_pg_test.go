package service

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/notify/model"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func withAdminChat(e *pgEnv) {
	chat := int64(-1001987654321)
	e.st.tg = settingssvc.Telegram{Enabled: true, BotUsername: "admin_bot", BotToken: "123:abc", HasToken: true, AdminChatID: &chat}
}

// TestScanLateWritesUserAndAdminNotice：已转入余额的迟到付款给用户写站内信、给管理员群组写提醒（邮箱打码）；
// 游标推进到这一案，再扫一轮不重复写。
func TestScanLateWritesUserAndAdminNotice(t *testing.T) {
	e := newPG(t)
	dir, _, subs := e.usePorts()
	uid := e.insertTestUser(t, dir)
	withAdminChat(e)

	caseID := uuid.MustParse("018f0000-0000-7000-8000-000000000601")
	at := scanFixedNow().Add(-10 * time.Minute)
	subs.late = []paymentsvc.LateAppliedNotice{
		{CaseID: caseID, UserID: uid, OrderNo: "PD20261110101", Amount: decimal.RequireFromString("72"), ResolvedAt: at},
	}
	e.svc.now = scanFixedNow

	if n, err := e.svc.Scan(e.ctx); err != nil || n != 1 {
		t.Fatalf("scan n=%d err=%v，应写 1 件用户站内信（管理员提醒不计入）", n, err)
	}

	var inbox []struct{ Subject, Body string }
	if err := e.scan(e.ctx, &inbox, `SELECT subject, body FROM notification_inbox WHERE user_id = ?`, uid); err != nil || len(inbox) != 1 {
		t.Fatalf("用户站内信应为 1 条: %v err %v", inbox, err)
	}
	if inbox[0].Subject != "付款已转入余额" ||
		inbox[0].Body != "订单 PD20261110101 已取消或已超时，但你的付款（72.00 元）之后才到账。这笔钱已自动转入你的账户余额，可在「订单」页用余额重新购买或续费。" {
		t.Fatalf("站内信内容不对: %+v", inbox[0])
	}

	var adminRows []deliveryRow
	for _, row := range tgdRows(t, e, ChannelTelegram) {
		if row.TemplateCode == TemplateAdminLateApplied {
			adminRows = append(adminRows, row)
		}
	}
	if len(adminRows) != 1 {
		t.Fatalf("应有 1 条管理员提醒投递，实际 %d", len(adminRows))
	}
	var raw struct{ PayloadEnc []byte }
	id := uuid.MustParse(adminRows[0].ID)
	if err := e.scan(e.ctx, &raw, `SELECT payload_enc FROM notification_deliveries WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	p := noticeOpenPayload(t, e, model.Delivery{ID: id, PayloadEnc: raw.PayloadEnc})
	if p.Vars["order_no"] != "PD20261110101" || p.Vars["amount"] != "72.00 元" || p.Vars["email"] == dir.emails[uid] {
		t.Fatalf("管理员提醒变量不对（邮箱应打码）: %v", p.Vars)
	}

	var cur time.Time
	if err := e.scan(e.ctx, &cur, `SELECT last_at FROM notify_scan_cursors WHERE name = 'late_applied'`); err != nil || !cur.Equal(at) {
		t.Fatalf("游标应推进到 %v，实际 %v err %v", at, cur, err)
	}
	if n, err := e.svc.Scan(e.ctx); err != nil || n != 0 {
		t.Fatalf("第二轮不应再写: n=%d err=%v", n, err)
	}
}

// TestScanLateWithoutAdminChat：没配管理员群组时只给用户写，不写管理员提醒，游标照样推进。
func TestScanLateWithoutAdminChat(t *testing.T) {
	e := newPG(t)
	dir, _, subs := e.usePorts()
	uid := e.insertTestUser(t, dir)

	at := scanFixedNow().Add(-5 * time.Minute)
	subs.late = []paymentsvc.LateAppliedNotice{
		{CaseID: uuid.MustParse("018f0000-0000-7000-8000-000000000602"), UserID: uid, OrderNo: "PD20261110102",
			Amount: decimal.RequireFromString("9.9"), ResolvedAt: at},
	}
	e.svc.now = scanFixedNow

	if n, err := e.svc.Scan(e.ctx); err != nil || n != 1 {
		t.Fatalf("scan n=%d err=%v，应只写 1 件用户站内信", n, err)
	}
	if got := noticeCountInbox(t, e, uid); got != 1 {
		t.Fatalf("用户站内信应为 1 条，实际 %d", got)
	}
	for _, row := range tgdRows(t, e, ChannelTelegram) {
		if row.TemplateCode == TemplateAdminLateApplied {
			t.Fatal("没配管理员群组不应写管理员提醒")
		}
	}
	var cur time.Time
	if err := e.scan(e.ctx, &cur, `SELECT last_at FROM notify_scan_cursors WHERE name = 'late_applied'`); err != nil || !cur.Equal(at) {
		t.Fatalf("游标应推进到 %v，实际 %v err %v", at, cur, err)
	}
}

// TestScanLateCursorStopsAtFailure：第二案的用户通知写失败时游标停在第一案，修好后补写第二案且第一案不重复。
func TestScanLateCursorStopsAtFailure(t *testing.T) {
	e := newPG(t)
	dir, _, subs := e.usePorts()
	uid := e.insertTestUser(t, dir)

	first := uuid.MustParse("018f0000-0000-7000-8000-000000000603")
	second := uuid.MustParse("018f0000-0000-7000-8000-000000000604")
	at := scanFixedNow().Add(-10 * time.Minute)
	subs.late = []paymentsvc.LateAppliedNotice{
		{CaseID: first, UserID: uid, OrderNo: "PD20261110103", Amount: decimal.RequireFromString("10"), ResolvedAt: at},
		{CaseID: second, UserID: uid, OrderNo: "PD20261110104", Amount: decimal.RequireFromString("20"), ResolvedAt: at.Add(time.Minute)},
	}
	e.svc.now = scanFixedNow
	good := e.svc.store
	e.svc.store = failEventStore{store: good, failKey: "late-applied:" + second.String()}

	if _, err := e.svc.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	var cur time.Time
	if err := e.scan(e.ctx, &cur, `SELECT last_at FROM notify_scan_cursors WHERE name = 'late_applied'`); err != nil || !cur.Equal(at) {
		t.Fatalf("游标应停在第一案 %v，实际 %v err %v", at, cur, err)
	}
	if got := noticeCountInbox(t, e, uid); got != 1 {
		t.Fatalf("应只写了第一案，站内信 %d 条", got)
	}

	e.svc.store = good
	if _, err := e.svc.Scan(e.ctx); err != nil {
		t.Fatal(err)
	}
	if got := noticeCountInbox(t, e, uid); got != 2 {
		t.Fatalf("修好后应补写第二案（共 2 条，第一案不重复），实际 %d", got)
	}
}
