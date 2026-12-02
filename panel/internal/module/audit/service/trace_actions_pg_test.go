package service

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/audit/repo"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/google/uuid"
)

func traceActGroup(set TraceActionSet, g string) *TraceActionGroup {
	for i := range set.Groups {
		if set.Groups[i].Group == g {
			return &set.Groups[i]
		}
	}
	return nil
}

// 操作排行：支付按订单号回挂下单 IP（不用支付商回调的 IP），挂不上的另数。
func TestTraceActionsPG(t *testing.T) {
	d := testkit.DB(t)
	ctx := testkit.TxCtx(t, d)
	svc := mustService(t, repo.New(d))

	userIP, gwIP, otherIP := randomDocIPv6(t), randomDocIPv6(t), randomDocIPv6(t)
	u := uuid.New()
	order, orphan := uuid.New(), uuid.New()
	w := func(e Event, ip string, anon bool) {
		t.Helper()
		c := userCtx(ctx, u, ip)
		if anon {
			c = anonCtxIP(ctx, ip)
		}
		if err := svc.Write(c, e); err != nil {
			t.Fatal(err)
		}
	}
	w(Event{Action: "user.login"}, userIP, false)
	w(Event{Action: "user.login"}, userIP, false)
	w(Event{Action: "subscription.link_rotated"}, otherIP, false)
	w(Event{Action: "order.created", ResourceType: "order", ResourceID: &order}, userIP, false)
	// 支付回调是支付商的 IP：order 能回挂到下单行，orphan 挂不上
	w(Event{Action: "payment.succeeded", ResourceType: "order", ResourceID: &order}, gwIP, true)
	w(Event{Action: "payment.succeeded", ResourceType: "order", ResourceID: &orphan}, gwIP, true)

	set, err := svc.TraceActions(ctx, TraceActionQuery{Since: time.Now().Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if g := traceActGroup(set, TraceActLogin); g == nil || g.Events < 2 {
		t.Fatalf("登录合计不对：%+v", set.Groups)
	}
	if g := traceActGroup(set, TraceActPayment); g == nil || g.Events < 1 {
		t.Fatalf("支付应回挂到下单行：%+v", set.Groups)
	}
	var found *TraceActionIP
	for i := range set.IPs {
		if set.IPs[i].IP == userIP {
			found = &set.IPs[i]
		}
		if set.IPs[i].IP == gwIP {
			t.Fatalf("支付商的回调 IP 不该出现在来源里：%+v", set.IPs[i])
		}
	}
	if found == nil || found.Counts[TraceActLogin] != 2 || found.Counts[TraceActOrder] != 1 || found.Counts[TraceActPayment] != 1 {
		t.Fatalf("下单 IP 上的次数不对：%+v", found)
	}
	if set.UnmatchedPayments < 1 {
		t.Fatalf("挂不上的支付应计入 UnmatchedPayments：%d", set.UnmatchedPayments)
	}
}
