package service

import (
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"
)

// TestRefundArrivingBeforeSuccessDoesNotSettleOrder 验证渠道通知乱序时：
// 若验签通过的 payment.refunded 先于同流水号 payment.succeeded 到达，
// 后到的 payment.succeeded 不得再调用 Settler 结算订单开通权益，且须记审计/告警。
func TestRefundArrivingBeforeSuccessDoesNotSettleOrder(t *testing.T) {
	e, ctx := newEnv(t)
	code := fakeCodePrefix + uuid.New().String()[:8]
	e.mkFakeProvider(t, ctx, code)
	user := e.mkUser(t, ctx)
	orderID, orderNo := e.mkOrder(t, ctx, user)
	intent := e.createIntent(t, ctx, code, orderID, orderNo, user, "9.90")

	payRef := "ref-oor-" + uuid.New().String()[:8]
	beforeCalls := e.settler.calls.Load()

	// 1. 退款通知先到（找不到收款，记 payment.refund_unhandled）
	ack1, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-refund-"+payRef, "payment.refunded", payRef, intent.OutTradeNo, 990))
	if err != nil || ack1.HTTPStatus != http.StatusOK {
		t.Fatalf("先到退款通知失败: status=%d err=%v body=%s", ack1.HTTPStatus, err, string(ack1.Body))
	}

	// 2. 滞后的付款成功回调到达（相同 PaymentRef，不同 EventID）
	ack2, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-paid-"+payRef, "payment.succeeded", payRef, intent.OutTradeNo, 990))
	if err != nil || ack2.HTTPStatus != http.StatusOK {
		t.Fatalf("滞后成功回调应回 200 免无限重试: status=%d err=%v body=%s", ack2.HTTPStatus, err, string(ack2.Body))
	}

	// 绝不能再结算订单或插入 succeeded 收款
	if got := e.settler.calls.Load() - beforeCalls; got != 0 {
		t.Fatalf("同流水已收到退款后，滞后付款成功回调仍触发 SettlePayment %d 次", got)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM payments WHERE provider_payment_id = ?`, payRef); n != 0 {
		t.Fatalf("同流水已收到退款后不应写入 succeeded 收款记录，实际 %d 行", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = 'payment.succeeded_after_refund' AND resource_id = ?`, orderID); n != 1 {
		t.Fatalf("应记录 1 条 payment.succeeded_after_refund 审计，实际 %d", n)
	}
}

// TestConcurrentRefundAndSuccessSerializeByPaymentKey 让同流水的 payment.refunded 与 payment.succeeded 真并发撞车，
// 两者在 LockPaymentKey 上串行：要么成功先入并产生带 payment_id 的 refund_unhandled，要么退款先到拦截成功，
// 两种顺序都不会静默丢失告警或产生重复结算，且账本始终平账。
func TestConcurrentRefundAndSuccessSerializeByPaymentKey(t *testing.T) {
	e, ctx := newCommitEnv(t)
	code := fakeCodePrefix + uuid.New().String()[:8]
	e.mkFakeProvider(t, ctx, code)
	user := e.mkUser(t, ctx)
	orderID, orderNo := e.mkOrder(t, ctx, user)
	intent := e.createIntent(t, ctx, code, orderID, orderNo, user, "9.90")
	payRef := "ref-conc-" + uuid.New().String()[:8]

	var wg sync.WaitGroup
	start := make(chan struct{})
	var acks [2]int
	var errsOut [2]error

	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-c-refund-"+payRef, "payment.refunded", payRef, intent.OutTradeNo, 990))
		acks[0], errsOut[0] = ack.HTTPStatus, err
	}()
	go func() {
		defer wg.Done()
		<-start
		ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-c-paid-"+payRef, "payment.succeeded", payRef, intent.OutTradeNo, 990))
		acks[1], errsOut[1] = ack.HTTPStatus, err
	}()
	close(start)
	wg.Wait()

	for i := range 2 {
		if errsOut[i] != nil || acks[i] != http.StatusOK {
			t.Fatalf("并发回调 #%d 失败: status=%d err=%v", i, acks[i], errsOut[i])
		}
	}

	payCount := e.count(t, ctx, `SELECT count(*) FROM payments WHERE provider_payment_id = ?`, payRef)
	if payCount > 1 {
		t.Fatalf("同一流水最多 1 笔收款，得 %d", payCount)
	}
	if payCount == 0 {
		if e.settler.calls.Load() != 0 {
			t.Fatalf("未落收款时不应调用 SettlePayment，实际 %d", e.settler.calls.Load())
		}
		if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = 'payment.succeeded_after_refund' AND resource_id = ?`, orderID); n != 1 {
			t.Fatalf("退款先到分支应有 1 条 payment.succeeded_after_refund 审计，实际 %d", n)
		}
	} else {
		if e.settler.calls.Load() != 1 {
			t.Fatalf("成功先到分支应恰好 1 次 SettlePayment，实际 %d", e.settler.calls.Load())
		}
		if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = 'payment.refund_unhandled' AND data->>'payment_id' <> ''`); n != 1 {
			t.Fatalf("成功先到后退款分支应有带 payment_id 的 refund_unhandled 审计，实际 %d", n)
		}
	}
	e.assertNoDrift(t, ctx)
}
