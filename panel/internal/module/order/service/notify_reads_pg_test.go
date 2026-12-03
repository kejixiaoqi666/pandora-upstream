package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// 管理员收款提醒要的「最近一笔收款」来自 payment 的批量读（OrderSummaries），order 不连 payment 的表：
// 渠道付的单带渠道名、方式、渠道单号；余额付满的单没有收款，三项为空。
func TestPaidForNotifyPaymentDetail(t *testing.T) {
	e, ctx := newEnv(t)
	planID, _, priceID := e.mkPlan(t, ctx, 3000, "month")
	code := payCode()
	e.mkPayProvider(t, ctx, code)

	// 渠道付：先发起支付，再推成功回调
	payer := e.mkUser(t, ctx)
	byChannel := e.buyNew(t, ctx, payer, planID, priceID, Checkout{})
	ref := "pay-ntf-" + randHex(8)
	e.payAndNotify(t, ctx, payer, byChannel.OrderID, code, ref)

	// 余额付满：当场开通，没有收款
	saver := e.mkUser(t, ctx)
	e.giveBalance(t, ctx, saver, 3000)
	byBalance := e.buyNew(t, ctx, saver, planID, priceID, Checkout{UseBalance: dec("30.00")})

	paid, err := e.svc.PaidForNotify(ctx, time.Time{}, uuid.Nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]PaidNotice{}
	for _, p := range paid {
		got[p.OrderID] = p
	}
	ch, ok := got[byChannel.OrderID]
	if !ok {
		t.Fatal("渠道付的单应进通知扫描")
	}
	if ch.ProviderName != "易支付测试" || ch.Method != "alipay" || ch.ProviderPayment != ref {
		t.Fatalf("渠道付的单应带收款明细: 渠道=%q 方式=%q 单号=%q", ch.ProviderName, ch.Method, ch.ProviderPayment)
	}
	mustEq(t, "渠道实付", ch.Payable, dec("30.00"))
	if ch.Interval != "month" || ch.IntervalCount != 1 || ch.PaidAt.IsZero() {
		t.Fatalf("周期快照或支付时间不对: %+v", ch)
	}
	bal, ok := got[byBalance.OrderID]
	if !ok {
		t.Fatal("余额付的单应进通知扫描")
	}
	if bal.ProviderName != "" || bal.Method != "" || bal.ProviderPayment != "" {
		t.Fatalf("余额付满的单没有收款，不该带渠道: 渠道=%q 方式=%q 单号=%q", bal.ProviderName, bal.Method, bal.ProviderPayment)
	}
	mustEq(t, "余额抵扣", bal.BalanceApplied, dec("30.00"))
}
