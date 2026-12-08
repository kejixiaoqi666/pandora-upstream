package service

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
)

// refundFirstCase 建一张 9.90 元的单，先推一条报了 refundCents 的退款通知（refundCents < 0 表示把这条事件的金额抹成
// 「不明」，模拟 00220 之前收到的事件），再推付款成功通知，返回订单、流水号与渠道代码。
func (e *env) refundFirstCase(t *testing.T, ctx context.Context, refundCents int64) (orderID uuid.UUID, payRef, code string) {
	t.Helper()
	code = fakeCodePrefix + uuid.New().String()[:8]
	e.mkFakeProvider(t, ctx, code)
	user := e.mkUser(t, ctx)
	orderID, orderNo := e.mkOrder(t, ctx, user)
	intent := e.createIntent(t, ctx, code, orderID, orderNo, user, "9.90")
	payRef = "ref-rf1-" + uuid.New().String()[:8]

	cents := refundCents
	if cents < 0 {
		cents = 990
	}
	if ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-refund-"+payRef, "payment.refunded", payRef, intent.OutTradeNo, cents)); err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("退款通知 %d %v", ack.HTTPStatus, err)
	}
	if refundCents < 0 {
		if err := e.exec(ctx, `UPDATE payment_events SET amount = NULL WHERE provider_payment_id = ? AND event_type = 'payment.refunded'`, payRef); err != nil {
			t.Fatal(err)
		}
	}
	if ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-paid-"+payRef, "payment.succeeded", payRef, intent.OutTradeNo, 990)); err != nil || ack.HTTPStatus != http.StatusOK {
		t.Fatalf("滞后的成功通知应回 200 免得渠道一直重推：%d %v %s", ack.HTTPStatus, err, string(ack.Body))
	}
	return orderID, payRef, code
}

func (e *env) refundFirstAlerts() int {
	n := 0
	for _, a := range e.alerts.list() {
		if strings.HasPrefix(a.Key, "payment_refund_first:") {
			n++
		}
	}
	return n
}

// 退款通知先到、金额正好等于实收：不结算、订单关单，收款照记，挂账当场收口为原路退款，账本归零，不再提醒。
func TestRefundBeforeSuccessFullRefundClosesCase(t *testing.T) {
	e, ctx := newEnv(t)
	orderID, payRef, code := e.refundFirstCase(t, ctx, 990)

	if n := e.settler.calls.Load(); n != 0 {
		t.Fatalf("退款先到后不应结算，SettlePayment 调了 %d 次", n)
	}
	if n := e.settler.closeCalls.Load(); n != 1 {
		t.Fatalf("应调一次 CloseRefundedOrder 关单，实际 %d", n)
	}
	var kind, status, amount string
	if err := e.row(ctx, `SELECT case_kind, status, amount::text FROM late_payment_cases WHERE order_id = ?`, orderID).Scan(&kind, &status, &amount); err != nil {
		t.Fatal(err)
	}
	if kind != string(CaseRefundBeforeSuccess) || status != string(LateRefunded) || amount != "9.90" {
		t.Fatalf("挂账案 %s/%s/%s，应 refund_before_success/refunded/9.90", kind, status, amount)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM payments WHERE provider_payment_id = ?`, payRef); n != 1 {
		t.Fatalf("收款应照记一行，实际 %d", n)
	}
	if !e.accountBalance(t, ctx, ledgersvc.PlatformAccount(ledgersvc.ChannelCash, code)).IsZero() ||
		!e.accountBalance(t, ctx, ledgersvc.PlatformAccount(ledgersvc.LatePaymentSuspense, ledgersvc.RefMain)).IsZero() {
		t.Fatal("全额退款收口后渠道现金与挂账都应为 0")
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = 'payment.succeeded_after_refund' AND resource_id = ?`, orderID); n != 1 {
		t.Fatalf("应有 1 条 payment.succeeded_after_refund 审计，实际 %d", n)
	}
	if n := e.refundFirstAlerts(); n != 0 {
		t.Fatalf("全额退款已收口，不应再提醒，实际 %d 条", n)
	}
	e.assertNoDrift(t, ctx)
}

// 退款少一分（部分退款）或金额不明：挂账留着（全额 9.90），进告警中心，账本平。
func TestRefundBeforeSuccessPartialOrUnknownStaysInSuspense(t *testing.T) {
	for name, refund := range map[string]int64{"差一分": 989, "金额不明": -1} {
		t.Run(name, func(t *testing.T) {
			e, ctx := newEnv(t)
			orderID, _, code := e.refundFirstCase(t, ctx, refund)

			if n := e.settler.calls.Load(); n != 0 {
				t.Fatalf("不应结算，SettlePayment 调了 %d 次", n)
			}
			var status, amount string
			if err := e.row(ctx, `SELECT status, amount::text FROM late_payment_cases WHERE order_id = ? AND case_kind = 'refund_before_success'`, orderID).Scan(&status, &amount); err != nil {
				t.Fatal(err)
			}
			if status != string(LateSuspense) || amount != "9.90" {
				t.Fatalf("挂账案 %s/%s，应 suspense/9.90", status, amount)
			}
			if got := e.accountBalance(t, ctx, ledgersvc.PlatformAccount(ledgersvc.ChannelCash, code)); !got.Equal(dec("9.90")) {
				t.Fatalf("渠道现金应记 9.90，得 %s", got)
			}
			if n := e.refundFirstAlerts(); n != 1 {
				t.Fatalf("应进告警中心 1 条，实际 %d", n)
			}
			e.assertNoDrift(t, ctx)
		})
	}
}

// 同流水的退款与成功通知真并发：两边在 LockPaymentKey 上串行。成功先到就照常结算（之后的退款按已有规则提醒）；
// 退款先到就挂账、不结算。两种顺序都只有一笔收款、账本平。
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
	for i, typ := range []string{"payment.refunded", "payment.succeeded"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ack, err := e.svc.HandleWebhook(ctx, code, fakeInbound("evt-c-"+typ+"-"+payRef, typ, payRef, intent.OutTradeNo, 990))
			acks[i], errsOut[i] = ack.HTTPStatus, err
		}()
	}
	close(start)
	wg.Wait()
	for i := range 2 {
		if errsOut[i] != nil || acks[i] != http.StatusOK {
			t.Fatalf("并发回调 #%d 失败: status=%d err=%v", i, acks[i], errsOut[i])
		}
	}

	if n := e.count(t, ctx, `SELECT count(*) FROM payments WHERE provider_payment_id = ?`, payRef); n != 1 {
		t.Fatalf("同一流水应恰好 1 笔收款，得 %d", n)
	}
	cases := e.count(t, ctx, `SELECT count(*) FROM late_payment_cases WHERE order_id = ? AND case_kind = 'refund_before_success'`, orderID)
	settled := e.settler.calls.Load()
	if cases+settled != 1 {
		t.Fatalf("要么结算一次、要么挂账一次：结算 %d 次、挂账 %d 个", settled, cases)
	}
	e.assertNoDrift(t, ctx)
}
