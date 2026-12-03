package app

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// moneyPathTables 是钱的真实路径用例前要清的表（CASCADE 带走订单行、预留、子表）；同包别的用例不碰这些表。
var moneyPathTables = []string{
	"orders", "late_payment_cases", "payment_events", "payments", "payment_intents",
	"balance_holds", "subscriptions", "ledger_entries", "ledger_transactions", "ledger_accounts",
	"notification_events", "notification_deliveries", "notification_inbox", "notify_scan_cursors",
	"commission_entries", "referrals",
}

// lateEnv 是迟到款用例的共同前置：一个假易支付渠道、一个 10 元月付套餐、配好 Telegram 管理员群组的管理员。
type lateEnv struct {
	*stack
	gw       *fakeGateway
	code     string
	planID   uuid.UUID
	priceID  uuid.UUID
	adminID  uuid.UUID
	adminTok string
}

func newLateEnv(t *testing.T) *lateEnv {
	t.Helper()
	s := newStack(t)
	testkit.Truncate(t, s.db, moneyPathTables...)
	e := &lateEnv{stack: s, gw: newFakeGateway(t)}
	e.code = s.epayProvider(e.gw.srv.URL)
	e.planID, e.priceID = s.plan(1000)
	e.adminID, e.adminTok = s.admin()
	chat := int64(-100777)
	token := "123456:fake-token"
	if err := s.svc.settings.SetTelegram(asAdmin(e.adminID), settingssvc.TelegramUpdate{
		Enabled: true, BotUsername: "pandora_test_bot", BotToken: &token, AdminChatSet: true, AdminChatID: &chat,
	}); err != nil {
		t.Fatal(err)
	}
	return e
}

// buyThenCancel 用户端下单、发起易支付、再取消（取消前向假网关查单，未付）；回订单 id 与商户单号。
func (e *lateEnv) buyThenCancel(tok string) (uuid.UUID, string) {
	e.t.Helper()
	orderID, outTradeNo := e.buyAndPay(tok, e.planID, e.priceID, e.code)
	e.gw.mode.Store(gwUnpaid)
	before := e.gw.queries.Load()
	if st, body := e.api(e.pub, tok, http.MethodPost, "/v1/orders/"+orderID.String()+"/cancel", ""); st != http.StatusOK {
		e.t.Fatalf("取消 %d %s", st, body)
	}
	if n := e.gw.queries.Load() - before; n != 1 {
		e.t.Fatalf("取消前应向渠道查一次单，查了 %d 次", n)
	}
	return orderID, outTradeNo
}

// balance 经用户端钱包接口读余额（分）。
func (e *lateEnv) balance(tok string) int64 {
	e.t.Helper()
	st, body := e.api(e.pub, tok, http.MethodGet, "/v1/me/balance", "")
	if st != http.StatusOK {
		e.t.Fatalf("钱包 %d %s", st, body)
	}
	return decode[struct {
		Balance int64 `json:"balance"`
	}](e.t, body).Balance
}

// lateCase 读原单的挂账案：必须是已转入余额的 released_order；回案 id 与记在案上的重买订单（没有为 nil）。
func (e *lateEnv) lateCase(orderID uuid.UUID) (uuid.UUID, *uuid.UUID) {
	e.t.Helper()
	var caseID uuid.UUID
	var status, kind string
	var rebuy *uuid.UUID
	e.scan(`SELECT id, status, case_kind, repurchase_order_id FROM late_payment_cases WHERE order_id = ?`,
		[]any{orderID}, &caseID, &status, &kind, &rebuy)
	if status != "applied" || kind != "released_order" {
		e.t.Fatalf("挂账案应为 released_order 且已转入余额，得到 %s / %s", kind, status)
	}
	return caseID, rebuy
}

// scanNotify 跑一轮 notify 扫描。
func (e *lateEnv) scanNotify() {
	e.t.Helper()
	if _, err := e.svc.notify.Scan(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

// assertLateApplied：原单仍是已取消、没有订阅、钱在余额里，「已转入余额」通知用户与管理员群组各一条。
func (e *lateEnv) assertLateApplied(userID, orderID uuid.UUID, tok string, cents int64) uuid.UUID {
	e.t.Helper()
	caseID, rebuy := e.lateCase(orderID)
	if rebuy != nil {
		e.t.Fatalf("不该重买，案上记了新单 %s", rebuy)
	}
	var orderStatus string
	e.scan(`SELECT status FROM orders WHERE id = ?`, []any{orderID}, &orderStatus)
	if orderStatus != "cancelled" {
		e.t.Fatalf("订单仍应是已取消，得到 %s", orderStatus)
	}
	if n := e.count(`SELECT count(*) FROM orders WHERE user_id = ?`, userID); n != 1 {
		e.t.Fatalf("不该多出订单，得到 %d 张", n)
	}
	if n := e.count(`SELECT count(*) FROM subscriptions WHERE user_id = ?`, userID); n != 0 {
		e.t.Fatalf("迟到付款不开通，得到 %d 份订阅", n)
	}
	if b := e.balance(tok); b != cents {
		e.t.Fatalf("用户钱包应为 %d 分，得到 %d", cents, b)
	}
	e.assertLedgerBalanced()
	e.scanNotify()
	for _, key := range []string{"late-applied:" + caseID.String(), "admin-late-applied:" + caseID.String()} {
		if n := e.count(`SELECT count(*) FROM notification_events WHERE dedupe_key = ?`, key); n != 1 {
			e.t.Fatalf("通知 %s 应有 1 条，得到 %d", key, n)
		}
	}
	if n := e.count(`SELECT count(*) FROM notification_inbox WHERE template_code = 'order.late_applied' AND user_id = ?`, userID); n != 1 {
		e.t.Fatalf("用户应有一条迟到付款到账站内信，得到 %d", n)
	}
	return caseID
}

// 迟到付款超出自动重买窗口（真实路径 B1）：用户端真接口下单、发起易支付、取消，关单超过 1 分钟后
// 渠道的成功回调带真签名经真路由推进来 → 进挂账并当场转入余额、不重买；notify 扫描后用户与管理员群组各一条通知；
// 账本每科目、每笔交易都平；同一回调重推不重复入账。关单 1 分钟内到的见 money_paths_repurchase_pg_test.go。
// 跑法：PANDORA_TEST_DATABASE_URL=… go test ./internal/app -run TestLatePaymentRealPath
func TestLatePaymentRealPath(t *testing.T) {
	e := newLateEnv(t)
	userID, tok := e.user()
	orderID, outTradeNo := e.buyThenCancel(tok)
	// 关单时刻推早 2 分钟：等同于关单 2 分钟后才到账（重买窗口按订单模块的时钟与库里的 cancelled_at 比）
	e.exec(`UPDATE orders SET cancelled_at = cancelled_at - interval '2 minutes' WHERE id = ?`, orderID)

	if st, body := e.epayCallback(e.code, "EP-LATE-1", outTradeNo, 1000); st != http.StatusOK || body != "success" {
		t.Fatalf("迟到回调 %d %s", st, body)
	}
	e.assertLateApplied(userID, orderID, tok, 1000)
	if n := e.count(`SELECT count(*) FROM ledger_transactions WHERE kind = 'late_payment_applied'`); n != 1 {
		t.Fatalf("late_payment_applied %d 笔", n)
	}
	if n := e.count(`SELECT count(*) FROM notification_deliveries WHERE template_code = 'admin.late_applied' AND channel = 'telegram'`); n != 1 {
		t.Fatalf("管理员群组 Telegram 投递应有 1 条，得到 %d", n)
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE action = 'order.late_repurchased' AND data->>'from_order_id' = ?`, orderID.String()); n != 0 {
		t.Fatalf("不该写重买审计，得到 %d", n)
	}
	// 再扫一轮不重复
	e.scanNotify()
	if n := e.count(`SELECT count(*) FROM notification_events WHERE dedupe_key LIKE '%late-applied:%'`); n != 2 {
		t.Fatalf("再扫一轮不应多写，得到 %d", n)
	}

	// 渠道重推同一笔：回 success，不再开案、不再入账
	if st, body := e.epayCallback(e.code, "EP-LATE-1", outTradeNo, 1000); st != http.StatusOK || body != "success" {
		t.Fatalf("重推 %d %s", st, body)
	}
	if n := e.count(`SELECT count(*) FROM late_payment_cases WHERE order_id = ?`, orderID); n != 1 {
		t.Fatalf("重推不应再开案，得到 %d", n)
	}
	if b := e.balance(tok); b != 1000 {
		t.Fatalf("重推后钱包仍应 1000 分，得到 %d", b)
	}
	e.assertLedgerBalanced()
}
