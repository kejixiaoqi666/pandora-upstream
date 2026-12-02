package service

import (
	"context"
	"errors"
	"net/http"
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
}
