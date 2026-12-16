package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

func TestRoutingPreferencesPG(t *testing.T) {
	e, ctx := newEnv(t)
	for i, role := range []string{"backup", "normal", "primary"} {
		p := e.mkFakeProvider(t, ctx, "fake-"+role)
		if err := e.exec(ctx, `UPDATE payment_providers SET routing_role=?, min_amount=?, fee_fixed=? WHERE id=?`, role, i*5, i, p.ID); err != nil {
			t.Fatal(err)
		}
	}
	check := func(yuan int64, first string, total int64, count int) {
		t.Helper()
		amount := decimal.NewFromInt(yuan)
		methods, err := e.svc.PaymentMethods(ctx, &amount)
		if err != nil || len(methods) != count || methods[0].Provider != "fake-"+first || !methods[0].Total.Equal(decimal.NewFromInt(total)) {
			t.Fatalf("应付 %d，期望 %s 实付 %d，得到 %+v，%v", yuan, first, total, methods, err)
		}
	}
	check(10, "primary", 12, 2)
	check(5, "normal", 6, 2)
	check(3, "backup", 3, 3)
	for _, role := range []string{"primary", "normal"} {
		for range 2 {
			e.svc.noteRouteFailure("fake-"+role, "alipay", uuid.New())
		}
	}
	check(10, "backup", 10, 1)
}

func TestRoutingEvidencePG(t *testing.T) {
	e, ctx := newEnv(t)
	a := e.mkFakeProvider(t, ctx, "fake-route-a")
	b := e.mkFakeProvider(t, ctx, "fake-route-b")
	now := time.Now()
	trial := func(user uuid.UUID, method string, at time.Time, paid bool) {
		t.Helper()
		id, no := e.mkOrder(t, ctx, user)
		intent := func(p providerRecord, m, suffix string, start time.Time) uuid.UUID {
			t.Helper()
			var key uuid.UUID
			if err := e.row(ctx, `INSERT INTO payment_intents(order_id,order_no,user_id,provider_id,out_trade_no,method,amount,status,http_method,redirect_url,created_at)
			 VALUES(?,?,?,?,?,?,9.90,'cancelled','GET','',?) RETURNING id`, id, no, user, p.ID, no+suffix, m, start).Scan(&key); err != nil {
				t.Fatal(err)
			}
			return key
		}
		intent(a, "alipay", "", at.Add(-2*time.Minute))
		intent(a, "alipay", "-2", at.Add(-time.Minute))
		key := intent(b, method, "-3", at.Add(-time.Second))
		if paid {
			if err := e.exec(ctx, `INSERT INTO payments(order_id,user_id,payment_intent_id,provider_id,provider_payment_id,amount,paid_at) VALUES(?,?,?,?,?,9.90,?)`, id, user, key, b.ID, no, at); err != nil {
				t.Fatal(err)
			}
		}
	}
	for range 3 {
		u := e.mkUser(t, ctx)
		trial(u, "alipay", now, true)
		trial(u, "alipay", now, true)
	}
	trial(e.mkUser(t, ctx), "wxpay", now, true)
	trial(e.mkUser(t, ctx), "alipay", now, false)
	trial(e.mkUser(t, ctx), "alipay", now.Add(-2*time.Hour), true)
	views, err := e.svc.ListProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if h := e.svc.routeSnapshot(ctx).health(routeKey{a.Code, "wxpay"}); h.Samples != 0 {
		t.Fatalf("更换支付方式被误判成同方式切换：%+v", h)
	}
	found := map[string]RouteHealth{}
	for _, v := range views {
		for _, h := range v.Routes {
			if h.Method == "alipay" {
				found[v.Code] = h
			}
		}
	}
	x, y := found[a.Code], found[b.Code]
	if x.Samples != 3 || x.Successes != 0 || x.State != "degraded" || x.LastIssueAt == nil || x.Weight >= 50 || x.Weight <= 0 || y.Samples != 3 || y.Successes != 3 || y.Weight <= 50 || y.State != "healthy" {
		t.Fatalf("换走=%+v 到账=%+v", x, y)
	}
	for range 2 {
		e.svc.noteRouteFailure(a.Code, "alipay", uuid.New())
	}
	methods, err := e.svc.PaymentMethods(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, m := range methods {
		if m.Provider == a.Code {
			t.Fatal("暂停渠道仍可见")
		}
		if m.Provider == b.Code {
			seen = true
		}
	}
	if !seen {
		t.Fatal("备用渠道消失")
	}
}
