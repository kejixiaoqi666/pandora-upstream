package service

import (
	"context"
	"slices"
	"sync"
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

// 定时连通测试的暂停记在库里：连续两次没连通的主收暂停、只列备用，面板重启（进程内状态清空）后探测前照样暂停；
// 复测连通即恢复。反例：一次没连通（重启前后各一次中间连通过）不暂停；全都连不通保留兜底；停收新单不留旧暂停；
// 隔太久的旧记录不算数。
func TestRoutingPingPauseSurvivesRestartPG(t *testing.T) {
	e, ctx := newEnv(t)
	now := time.Now()
	e.svc.now = func() time.Time { return now }
	primary := e.mkFakeProvider(t, ctx, "fake-ping-primary")
	backup := e.mkFakeProvider(t, ctx, "fake-ping-backup")
	for code, role := range map[string]string{primary.Code: "primary", backup.Code: "backup"} {
		if err := e.exec(ctx, `UPDATE payment_providers SET routing_role=? WHERE code=?`, role, code); err != nil {
			t.Fatal(err)
		}
	}
	restart := func() { e.svc.routing = routeTracker{} }
	ping := func(okPrimary, okBackup bool) map[string]int {
		t.Helper()
		now = now.Add(5 * time.Minute)
		res := []ProviderPing{{Code: primary.Code, OK: okPrimary}, {Code: backup.Code, OK: okBackup}}
		if err := e.svc.notePings(ctx, res); err != nil {
			t.Fatal(err)
		}
		return map[string]int{primary.Code: res[0].Fails, backup.Code: res[1].Fails}
	}
	shown := func() []string {
		t.Helper()
		amount := decimal.NewFromInt(15)
		methods, err := e.svc.PaymentMethods(ctx, &amount)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range methods {
			if m.Provider == primary.Code || m.Provider == backup.Code {
				out = append(out, m.Provider)
			}
		}
		return out
	}
	only := func(phase string, want ...string) {
		t.Helper()
		if got := shown(); !slices.Equal(got, want) {
			t.Fatalf("%s：用户看到 %v，期望 %v", phase, got, want)
		}
	}

	// 一次抖动：没连通一次 → 重启 → 不暂停；连通后清零，再没连通一次仍只算 1
	ping(false, true)
	restart()
	only("一次没连通后重启", primary.Code)
	ping(true, true)
	restart()
	if f := ping(false, true); f[primary.Code] != 1 {
		t.Fatalf("连通过之后重新计数，得 %v", f)
	}
	ping(true, true)

	// 连续两次没连通：只列备用；重启后探测前、复测仍没连通都只列备用
	ping(false, true)
	if f := ping(false, true); f[primary.Code] != 2 || f[backup.Code] != 0 {
		t.Fatal(f)
	}
	only("连续两次没连通", backup.Code)
	restart()
	only("重启后、探测前", backup.Code)
	if h := e.svc.routeSnapshot(ctx).health(routeKey{primary.Code, "alipay"}); h.State != "paused" || h.Weight != 0 || h.LastIssueAt == nil {
		t.Fatalf("重启后后台也该看到暂停：%+v", h)
	}
	if f := ping(false, true); f[primary.Code] != 3 {
		t.Fatalf("重启后接着数，得 %v", f)
	}
	only("重启后复测仍没连通", backup.Code)

	// 复测连通：恢复，重启后也不再暂停
	ping(true, true)
	only("复测连通", primary.Code)
	restart()
	only("复测连通后重启", primary.Code)

	// 全都连不通：这个方式无路可付，重启后照旧保留兜底
	ping(false, false)
	ping(false, false)
	restart()
	if got := shown(); len(got) != 2 {
		t.Fatalf("全都连不通后重启：两个都该保留兜底，得 %v", got)
	}

	// 停收新单的不留旧暂停：这一轮没测到就清掉，重新收单后不带着旧暂停
	ping(true, true)
	ping(false, true)
	ping(false, true)
	if err := e.exec(ctx, `UPDATE payment_providers SET accepting_new=false WHERE code=?`, primary.Code); err != nil {
		t.Fatal(err)
	}
	now = now.Add(5 * time.Minute)
	if err := e.svc.notePings(ctx, []ProviderPing{{Code: backup.Code, OK: true}}); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `UPDATE payment_providers SET accepting_new=true WHERE code=?`, primary.Code); err != nil {
		t.Fatal(err)
	}
	restart()
	only("停收新单一轮后重新收单", primary.Code)

	// 隔太久的旧记录不算数：暂停 3 小时后没再测过，重启后不暂停，新的一次没连通从 1 数起
	ping(false, true)
	ping(false, true)
	now = now.Add(3 * time.Hour)
	restart()
	only("旧暂停过期后重启", primary.Code)
	if f := ping(false, true); f[primary.Code] != 1 {
		t.Fatalf("过期的旧记录不连上新的一次，得 %v", f)
	}
}

// 重启后第一次读暂停记录还没回来时，并发进来的请求不能拿空快照把已暂停的主收当成健康：要等那次读完。
// 用另一事务锁住 payment_provider_pings 挡住第一个请求的读，确认它在等锁后再发第二个请求。
func TestRoutingColdStartWaitsForPingsPG(t *testing.T) {
	e, ctx := newCommitEnv(t)
	primary := e.mkFakeProvider(t, ctx, "fake-cold-primary")
	backup := e.mkFakeProvider(t, ctx, "fake-cold-backup")
	for code, role := range map[string]string{primary.Code: "primary", backup.Code: "backup"} {
		if err := e.exec(ctx, `UPDATE payment_providers SET routing_role=? WHERE code=?`, role, code); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := e.svc.notePings(ctx, []ProviderPing{{Code: primary.Code}, {Code: backup.Code, OK: true}}); err != nil {
			t.Fatal(err)
		}
	}
	e.svc.routing = routeTracker{} // 重启
	first := func() string {
		amount := decimal.NewFromInt(15)
		methods, err := e.svc.PaymentMethods(ctx, &amount)
		if err != nil {
			return err.Error()
		}
		for _, m := range methods {
			if m.Provider == primary.Code || m.Provider == backup.Code {
				return m.Provider
			}
		}
		return ""
	}
	locked, release, unlocked := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		unlocked <- e.txm.Do(ctx, func(ctx context.Context) error {
			if err := e.exec(ctx, `LOCK TABLE payment_provider_pings IN ACCESS EXCLUSIVE MODE`); err != nil {
				return err
			}
			close(locked)
			<-release
			return nil
		})
	}()
	<-locked
	var once sync.Once
	open := func() { once.Do(func() { close(release) }) }
	t.Cleanup(open) // 失败时也放开锁，免得收尾的清表卡住
	a, b := make(chan string, 1), make(chan string, 1)
	go func() { a <- first() }()
	for e.count(t, ctx, `SELECT count(*) FROM pg_locks l JOIN pg_class c ON c.oid = l.relation WHERE c.relname = 'payment_provider_pings' AND NOT l.granted`) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	go func() { b <- first() }()
	select {
	case got := <-b:
		t.Fatalf("第一次读库还没回来，第二个请求不该先返回：%s", got)
	case <-time.After(150 * time.Millisecond):
	}
	open()
	if err := <-unlocked; err != nil {
		t.Fatal(err)
	}
	if x, y := <-a, <-b; x != backup.Code || y != backup.Code {
		t.Fatalf("重启后两个并发请求都该只看到备用：%s %s", x, y)
	}
}
