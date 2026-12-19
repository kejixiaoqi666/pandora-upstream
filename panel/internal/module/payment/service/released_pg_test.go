package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	"github.com/google/uuid"
)

// releasedWebhook 造一张订单、让桩 Settler 对它回 released_order 拒收，再收一笔 9.90 的线上付款回调。
func releasedWebhook(t *testing.T, e *env, ctx context.Context, notPayable error) (user, orderID uuid.UUID) {
	t.Helper()
	user = e.mkUser(t, ctx)
	code := "fake-rel-" + uuid.New().String()[:8]
	_ = e.mkFakeProvider(t, ctx, code)
	orderID, orderNo := e.mkOrder(t, ctx, user)
	e.settler.mu.Lock()
	e.settler.notPayable[orderID] = notPayable
	e.settler.mu.Unlock()
	intent := e.createIntent(t, ctx, code, orderID, orderNo, user, "9.90")
	in := fakeInbound("evt-rel-"+orderID.String()[:8], "payment.succeeded", "pay-rel-"+orderID.String()[:8], intent.OutTradeNo, 990)
	ack, err := e.svc.HandleWebhook(ctx, code, in)
	if err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("回调 %d %s %v", ack.HTTPStatus, string(ack.Body), err)
	}
	return user, orderID
}

// 订单取消或超时后才到的款：同一事务里由系统自动转入用户余额，不再等人工（用户 2026-11-10 定）。
func TestWebhookReleasedOrderAppliesToBalance(t *testing.T) {
	for _, status := range []string{"cancelled", "expired"} {
		t.Run(status, func(t *testing.T) {
			e, ctx := newEnv(t)
			user, orderID := releasedWebhook(t, e, ctx, NotPayable(CaseReleasedOrder, status))

			var kind, lstatus, reason, amt string
			if err := e.row(ctx, `SELECT case_kind, status, resolution_reason, amount::text FROM late_payment_cases WHERE order_id = ?`, orderID).
				Scan(&kind, &lstatus, &reason, &amt); err != nil {
				t.Fatal(err)
			}
			if kind != string(CaseReleasedOrder) || lstatus != string(LateApplied) || reason != releasedApplyReason {
				t.Fatalf("挂账案 kind=%s status=%s reason=%q", kind, lstatus, reason)
			}
			if !dec(amt).Equal(dec("9.90")) {
				t.Fatalf("amount=%s", amt)
			}
			if e.ledgerTxnCount(t, ctx, ledgersvc.KindLatePaymentSuspense) != 1 || e.ledgerTxnCount(t, ctx, ledgersvc.KindLatePaymentApplied) != 1 {
				t.Fatal("应各有一笔 late_payment_suspense 与 late_payment_applied")
			}
			susp := ledgersvc.PlatformAccount(ledgersvc.LatePaymentSuspense, ledgersvc.RefMain)
			if !e.accountBalance(t, ctx, susp).IsZero() {
				t.Fatalf("挂账科目余额 %s", e.accountBalance(t, ctx, susp))
			}
			ub := ledgersvc.UserAccount(ledgersvc.UserBalance, user)
			if !e.accountBalance(t, ctx, ub).Equal(dec("9.90")) {
				t.Fatalf("用户余额 %s", e.accountBalance(t, ctx, ub))
			}
		})
	}
}

// 注销账号时取消的订单（NotPayableManual）：钱不能进已注销账号的余额，仍留在挂账等后台处理。
func TestWebhookReleasedOrderManualStaysSuspense(t *testing.T) {
	e, ctx := newEnv(t)
	user, orderID := releasedWebhook(t, e, ctx, NotPayableManual(CaseReleasedOrder, "cancelled"))

	var lstatus string
	if err := e.row(ctx, `SELECT status FROM late_payment_cases WHERE order_id = ?`, orderID).Scan(&lstatus); err != nil {
		t.Fatal(err)
	}
	if lstatus != string(LateSuspense) {
		t.Fatalf("应留在挂账，得到 %s", lstatus)
	}
	if e.ledgerTxnCount(t, ctx, ledgersvc.KindLatePaymentApplied) != 0 {
		t.Fatal("不应转入余额")
	}
	ub := ledgersvc.UserAccount(ledgersvc.UserBalance, user)
	if !e.accountBalance(t, ctx, ub).IsZero() {
		t.Fatalf("用户余额应为 0，得到 %s", e.accountBalance(t, ctx, ub))
	}
}

// 通知读取面：只返回已转入余额的 released_order 案，仍在挂账的不返回；游标之后没有新案时为空。
func TestLateAppliedForNotify(t *testing.T) {
	e, ctx := newEnv(t)
	user, orderID := releasedWebhook(t, e, ctx, NotPayable(CaseReleasedOrder, "cancelled"))
	_, _ = releasedWebhook(t, e, ctx, NotPayableManual(CaseReleasedOrder, "cancelled"))

	got, err := e.svc.LateAppliedForNotify(ctx, time.Time{}, uuid.Nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].UserID != user || !got[0].Amount.Equal(dec("9.90")) || got[0].OrderNo == "" || got[0].ResolvedAt.IsZero() {
		t.Fatalf("应只返回已转入余额的一案: %+v (order %s)", got, orderID)
	}
	next, err := e.svc.LateAppliedForNotify(ctx, got[0].ResolvedAt, got[0].CaseID, 10)
	if err != nil || len(next) != 0 {
		t.Fatalf("游标之后应为空: %+v err %v", next, err)
	}
}

// 到账待处理提醒的读取面：只返回仍挂着的案（已自动转入余额的不返回）；到账晚于 before 的先不返回；游标之后为空。
func TestLateHeldForNotify(t *testing.T) {
	e, ctx := newEnv(t)
	_, _ = releasedWebhook(t, e, ctx, NotPayable(CaseReleasedOrder, "cancelled"))
	held, orderID := releasedWebhook(t, e, ctx, NotPayableManual(CaseReleasedOrder, "cancelled"))

	far := time.Now().Add(time.Hour)
	got, err := e.svc.LateHeldForNotify(ctx, time.Time{}, uuid.Nil, far, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].UserID != held || got[0].CaseKind != string(CaseReleasedOrder) || !got[0].Amount.Equal(dec("9.90")) || got[0].OrderNo == "" {
		t.Fatalf("应只返回仍挂着的一案: %+v (order %s)", got, orderID)
	}
	if early, err := e.svc.LateHeldForNotify(ctx, time.Time{}, uuid.Nil, got[0].ReceivedAt.Add(-time.Second), 10); err != nil || len(early) != 0 {
		t.Fatalf("到账晚于 before 的不该返回: %+v err %v", early, err)
	}
	if next, err := e.svc.LateHeldForNotify(ctx, got[0].ReceivedAt, got[0].CaseID, far, 10); err != nil || len(next) != 0 {
		t.Fatalf("游标之后应为空: %+v err %v", next, err)
	}
}
