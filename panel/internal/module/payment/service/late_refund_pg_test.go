package service

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	"github.com/google/uuid"
)

// lateRefundCase 造一笔挂账：渠道可带手续费加收（fixed、percent 给空串表示不加收），
// 订单被桩 Settler 拒收为 excess_capture；返回渠道码、收款号、商户单号、案 id 与用户。
func (e *env) lateRefundCase(t *testing.T, ctx context.Context, fixed, percent string, cents int64) (code, payRef, outTradeNo string, caseID, user uuid.UUID) {
	t.Helper()
	user = e.mkUser(t, ctx)
	code = "fake-rf-" + uuid.New().String()[:8]
	_ = e.mkFakeProvider(t, ctx, code)
	if fixed != "" {
		e.setFee(t, ctx, code, fixed, percent)
	}
	orderID, orderNo := e.mkOrder(t, ctx, user)
	e.settler.mu.Lock()
	e.settler.notPayable[orderID] = NotPayable(CaseExcessCapture, "paid")
	e.settler.mu.Unlock()
	intent := e.createIntent(t, ctx, code, orderID, orderNo, user, "9.90")
	outTradeNo = intent.OutTradeNo
	payRef = "pay-rf-" + uuid.New().String()[:8]
	ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-rf-"+payRef, "payment.succeeded", payRef, outTradeNo, cents))
	if err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("开挂账回调 %d %s %v", ack.HTTPStatus, string(ack.Body), err)
	}
	if err := e.row(ctx, `SELECT id FROM late_payment_cases WHERE order_id = ?`, orderID).Scan(&caseID); err != nil {
		t.Fatal(err)
	}
	return code, payRef, outTradeNo, caseID, user
}

func (e *env) lateCaseStatus(t *testing.T, ctx context.Context, caseID uuid.UUID) string {
	t.Helper()
	var st string
	if err := e.row(ctx, `SELECT status FROM late_payment_cases WHERE id = ?`, caseID).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

// 后台标记渠道已原路退款：冲销挂账分录（含手续费加收），案变 refunded，余额不动；再处理一次、再转入余额都被拒。
func TestMarkLateRefunded(t *testing.T) {
	e, ctx := newEnv(t)
	code, _, _, caseID, user := e.lateRefundCase(t, ctx, "0.30", "2", 1040)
	susp := ledgersvc.PlatformAccount(ledgersvc.LatePaymentSuspense, ledgersvc.RefMain)
	cash := ledgersvc.PlatformAccount(ledgersvc.ChannelCash, code)
	surRev := ledgersvc.PlatformAccount(ledgersvc.PlatformRevenue, ledgersvc.RefSurcharge)
	if !e.accountBalance(t, ctx, susp).Equal(dec("9.90")) || !e.accountBalance(t, ctx, cash).Equal(dec("10.40")) ||
		!e.accountBalance(t, ctx, surRev).Equal(dec("0.50")) {
		t.Fatalf("挂账前：挂账 %s 渠道现金 %s 加收 %s", e.accountBalance(t, ctx, susp), e.accountBalance(t, ctx, cash), e.accountBalance(t, ctx, surRev))
	}

	if _, err := e.svc.MarkLateRefunded(ctx, caseID, "短"); err == nil {
		t.Fatal("原因太短应拒绝")
	}
	txnID, err := e.svc.MarkLateRefunded(ctx, caseID, "用户向渠道投诉，已全额原路退款")
	if err != nil || txnID == uuid.Nil {
		t.Fatalf("标记已退款 %v %v", txnID, err)
	}
	if got := e.lateCaseStatus(t, ctx, caseID); got != string(LateRefunded) {
		t.Fatalf("状态 %s", got)
	}
	if e.ledgerTxnCount(t, ctx, ledgersvc.KindLatePaymentRefunded) != 1 || e.ledgerTxnCount(t, ctx, ledgersvc.KindLatePaymentApplied) != 0 {
		t.Fatal("应有一笔 late_payment_refunded、没有 late_payment_applied")
	}
	if !e.accountBalance(t, ctx, susp).IsZero() || !e.accountBalance(t, ctx, cash).IsZero() || !e.accountBalance(t, ctx, surRev).IsZero() {
		t.Fatalf("冲销后：挂账 %s 渠道现金 %s 加收 %s，应都为 0", e.accountBalance(t, ctx, susp), e.accountBalance(t, ctx, cash), e.accountBalance(t, ctx, surRev))
	}
	if !e.accountBalance(t, ctx, ledgersvc.UserAccount(ledgersvc.UserBalance, user)).IsZero() {
		t.Fatal("用户余额不应有变动")
	}
	if e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = 'late_payment.refunded'`) != 1 {
		t.Fatal("应有一条 late_payment.refunded 审计")
	}
	e.assertNoDrift(t, ctx)

	if _, err := e.svc.MarkLateRefunded(ctx, caseID, "再标记一次不应成功"); !errors.Is(err, ErrCaseResolved) {
		t.Fatalf("重复标记应 ErrCaseResolved，得 %v", err)
	}
	if _, err := e.svc.ApplyLatePayment(ctx, caseID, "已退款后不应再转余额"); !errors.Is(err, ErrCaseResolved) {
		t.Fatalf("已退款再转余额应 ErrCaseResolved，得 %v", err)
	}
}

// 已转入余额的案不能再标记已退款。
func TestMarkLateRefundedRejectsApplied(t *testing.T) {
	e, ctx := newEnv(t)
	_, _, _, caseID, _ := e.lateRefundCase(t, ctx, "", "", 990)
	if _, err := e.svc.ApplyLatePayment(ctx, caseID, "核实后转入余额"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.MarkLateRefunded(ctx, caseID, "转入后又标记已退款"); !errors.Is(err, ErrCaseResolved) {
		t.Fatalf("应 ErrCaseResolved，得 %v", err)
	}
}

// 渠道退款回调（全额）自动收口挂账案；部分退款不收口；退款回调重投幂等。
func TestRefundCallbackClosesLateCase(t *testing.T) {
	e, ctx := newEnv(t)
	code, payRef, outTradeNo, caseID, _ := e.lateRefundCase(t, ctx, "", "", 990)

	// 部分退款：不收口，事件按已忽略处理
	ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-rf-part-"+payRef, "payment.refunded", payRef, outTradeNo, 500))
	if err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("部分退款回调 %d %s %v", ack.HTTPStatus, string(ack.Body), err)
	}
	if got := e.lateCaseStatus(t, ctx, caseID); got != string(LateSuspense) {
		t.Fatalf("部分退款不应收口，状态 %s", got)
	}
	e.assertRefundAlerts(t, ctx, "部分退款")

	// 全额退款：自动收口
	ack, err = e.svc.HandleWebhook(ctx, code, fakeInbound("evt-rf-full-"+payRef, "payment.refunded", payRef, outTradeNo, 990))
	if err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("全额退款回调 %d %s %v", ack.HTTPStatus, string(ack.Body), err)
	}
	if got := e.lateCaseStatus(t, ctx, caseID); got != string(LateRefunded) {
		t.Fatalf("全额退款应收口，状态 %s", got)
	}
	var reason string
	if err := e.row(ctx, `SELECT resolution_reason FROM late_payment_cases WHERE id = ?`, caseID).Scan(&reason); err != nil || reason != refundedByCallbackReason {
		t.Fatalf("理由 %q err=%v", reason, err)
	}
	e.assertNoDrift(t, ctx)

	// 同一事件重投：幂等，不再记账
	ack, err = e.svc.HandleWebhook(ctx, code, fakeInbound("evt-rf-full-"+payRef, "payment.refunded", payRef, outTradeNo, 990))
	if err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("重投 %d %s %v", ack.HTTPStatus, string(ack.Body), err)
	}
	if e.ledgerTxnCount(t, ctx, ledgersvc.KindLatePaymentRefunded) != 1 {
		t.Fatal("重投不应再记冲销")
	}
	// 渠道换个事件号再推一次同一笔退款：案已是 refunded，只记 Info，不再提醒
	if ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-rf-again-"+payRef, "payment.refunded", payRef, outTradeNo, 990)); err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("重复通知 %d %s %v", ack.HTTPStatus, string(ack.Body), err)
	}
	e.assertRefundAlerts(t, ctx, "部分退款")
}

// assertRefundAlerts 核对到目前为止没能自动处理的退款提醒：每条一次审计、一条告警，标题含给定的原因（按顺序）。
func (e *env) assertRefundAlerts(t *testing.T, ctx context.Context, whys ...string) {
	t.Helper()
	got := e.alerts.list()
	if len(got) != len(whys) {
		t.Fatalf("告警 %d 条，期望 %d：%+v", len(got), len(whys), got)
	}
	for i, why := range whys {
		if !strings.Contains(got[i].Title, why) || !strings.HasPrefix(got[i].Key, "payment_refund:") {
			t.Fatalf("第 %d 条告警 %+v，期望标题含 %q", i, got[i], why)
		}
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = 'payment.refund_unhandled'`); n != int64(len(whys)) {
		t.Fatalf("payment.refund_unhandled 审计 %d 条，期望 %d", n, len(whys))
	}
}

// 没能自动处理的退款通知（S1、J3）：找不到收款、已结清的单被退款、迟到款已转入余额后又退款，
// 都不动钱、事件按已忽略收尾，但写审计、进告警中心。
func TestRefundCallbackUnhandledAlerts(t *testing.T) {
	e, ctx := newEnv(t)
	balanceBefore := func(user uuid.UUID) string {
		return e.accountBalance(t, ctx, ledgersvc.UserAccount(ledgersvc.UserBalance, user)).StringFixed(2)
	}

	// 退款通知先于付款成功到达：找不到收款
	code, payRef, outTradeNo, caseID, user := e.lateRefundCase(t, ctx, "", "", 990)
	if ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-rf-unknown", "payment.refunded", "pay-rf-unknown", outTradeNo, 990)); err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("未知收款的退款 %d %s %v", ack.HTTPStatus, string(ack.Body), err)
	}
	e.assertRefundAlerts(t, ctx, "找不到这笔收款")

	// 迟到款已转入余额，渠道又退了：余额不自动扣回
	if _, err := e.svc.ApplyLatePayment(ctx, caseID, "转入余额后渠道又退款"); err != nil {
		t.Fatal(err)
	}
	bal := balanceBefore(user)
	if ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-rf-applied-"+payRef, "payment.refunded", payRef, outTradeNo, 990)); err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("已转入余额的退款 %d %s %v", ack.HTTPStatus, string(ack.Body), err)
	}
	if got := e.lateCaseStatus(t, ctx, caseID); got != string(LateApplied) || balanceBefore(user) != bal {
		t.Fatalf("案状态 %s、余额 %s → %s，期望 applied 且余额不动", got, bal, balanceBefore(user))
	}
	e.assertRefundAlerts(t, ctx, "找不到这笔收款", "已转入用户余额")

	// 正常结清的单被渠道退款
	user2 := e.mkUser(t, ctx)
	orderID, orderNo := e.mkOrder(t, ctx, user2)
	intent := e.createIntent(t, ctx, code, orderID, orderNo, user2, "9.90")
	if ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-ok-paid", "payment.succeeded", "pay-ok-paid", intent.OutTradeNo, 990)); err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("正常付款 %d %s %v", ack.HTTPStatus, string(ack.Body), err)
	}
	if ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-ok-refund", "payment.refunded", "pay-ok-paid", intent.OutTradeNo, 990)); err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("结清单的退款 %d %s %v", ack.HTTPStatus, string(ack.Body), err)
	}
	e.assertRefundAlerts(t, ctx, "找不到这笔收款", "已转入用户余额", "已正常结清")
	var resID uuid.UUID
	if err := e.row(ctx, `SELECT resource_id FROM audit_events WHERE action = 'payment.refund_unhandled' ORDER BY id DESC LIMIT 1`).Scan(&resID); err != nil {
		t.Fatal(err)
	}
	var payID uuid.UUID
	if err := e.row(ctx, `SELECT id FROM payments WHERE provider_payment_id = 'pay-ok-paid'`).Scan(&payID); err != nil || payID != resID {
		t.Fatalf("审计应挂在收款 %s 上，实际 %s（err=%v）", payID, resID, err)
	}
	e.assertNoDrift(t, ctx)
}
