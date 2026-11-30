package service

import (
	"slices"
	"testing"
	"time"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/google/uuid"
)

// 按「当前订阅的主流量配额行」的已用量圈人与取值：当前订阅与到期筛选同一排序；主流量行是 traffic.bytes 里
// period_start 最新、同起点 period 升序的第一条（与后台列表「本期流量」同一行）。
func TestOpsTrafficPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	now := time.Now().UTC().Truncate(time.Microsecond)

	planLim, verLim := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(1000)})
	planUnl, verUnl := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, nil})
	planMulti, verMulti := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(1000)}, quotaSpec{MetricTraffic, PeriodDay, i64(100)})
	planZero, verZero := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(0)})

	setUsed := func(subID uuid.UUID, period string, n int64) {
		t.Helper()
		e.exec(t, ctx, `UPDATE quota_balances SET consumed = ? WHERE subscription_id = ? AND metric = ? AND period = ?`, n, subID, MetricTraffic, period)
	}
	live := func(subID uuid.UUID) { expireSetPeriod(t, e, ctx, subID, StatusActive, now.Add(48*time.Hour)) }

	a, b, c, d, f, g, h := newUser(t, e, ctx), newUser(t, e, ctx), newUser(t, e, ctx), newUser(t, e, ctx), newUser(t, e, ctx), newUser(t, e, ctx), newUser(t, e, ctx)

	subA := provision(t, e, ctx, a, planLim, verLim, "A")
	live(subA.ID)
	setUsed(subA.ID, PeriodCycle, 500)
	subB := provision(t, e, ctx, b, planLim, verLim, "B")
	live(subB.ID)
	setUsed(subB.ID, PeriodCycle, 950)
	subC := provision(t, e, ctx, c, planUnl, verUnl, "C")
	live(subC.ID)
	setUsed(subC.ID, PeriodCycle, 1_000_000)
	// d 没有订阅
	// f：周期行已用 800、日行只有 5，主流量行必须是周期行
	subF := provision(t, e, ctx, f, planMulti, verMulti, "F")
	live(subF.ID)
	setUsed(subF.ID, PeriodCycle, 800)
	setUsed(subF.ID, PeriodDay, 5)
	// g：上限 0
	subG := provision(t, e, ctx, g, planZero, verZero, "G")
	live(subG.ID)
	// h：旧的已过期订阅用了 999，生效的当前订阅只用了 1，当前订阅是后者
	oldH := provision(t, e, ctx, h, planLim, verLim, "H-旧")
	expireSetPeriod(t, e, ctx, oldH.ID, StatusExpired, now.Add(-72*time.Hour))
	setUsed(oldH.ID, PeriodCycle, 999)
	subH := provision(t, e, ctx, h, planLim, verLim, "H-新")
	live(subH.ID)
	setUsed(subH.ID, PeriodCycle, 1)

	names := map[uuid.UUID]string{a: "A", b: "B", c: "C", d: "D", f: "F", g: "G", h: "H"}
	scope := []uuid.UUID{a, b, c, d, f, g, h}
	hits := func(tf identitysvc.TrafficFilter) string {
		t.Helper()
		ids, err := e.svc.UserIDsByTraffic(ctx, tf)
		if err != nil {
			t.Fatal(err)
		}
		out := ""
		for _, id := range scope {
			if slices.Contains(ids, id) {
				out += names[id]
			}
		}
		return out
	}
	i := func(n int64) *int64 { return &n }
	p := func(n int) *int { return &n }

	for _, tc := range []struct {
		name string
		tf   identitysvc.TrafficFilter
		want string
	}{
		{"已用不少于 500（含边界；不限量的也算已用；f 取周期行 800）", identitysvc.TrafficFilter{UsedMin: i(500)}, "ABCF"},
		{"已用不多于 500（含边界；g 用了 0；h 取当前订阅的 1）", identitysvc.TrafficFilter{UsedMax: i(500)}, "AGH"},
		{"已用 500 到 900", identitysvc.TrafficFilter{UsedMin: i(500), UsedMax: i(900)}, "AF"},
		{"已用比例不少于 50%（含边界；不限量不满足；上限 0 算已用满）", identitysvc.TrafficFilter{PctMin: p(50)}, "ABFG"},
		{"已用比例不少于 95%", identitysvc.TrafficFilter{PctMin: p(95)}, "BG"},
		{"已用比例不少于 100%", identitysvc.TrafficFilter{PctMin: p(100)}, "G"},
		{"比例加字节取交集", identitysvc.TrafficFilter{UsedMin: i(900), PctMin: p(50)}, "B"},
		{"没有人满足", identitysvc.TrafficFilter{UsedMin: i(2_000_000)}, ""},
	} {
		if got := hits(tc.tf); got != tc.want {
			t.Fatalf("%s：命中 %q，期望 %q", tc.name, got, tc.want)
		}
	}

	used, err := e.svc.TrafficUsed(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	want := map[uuid.UUID]int64{a: 500, b: 950, c: 1_000_000, f: 800, g: 0, h: 1}
	if _, ok := used[d]; ok || len(used) != len(want) {
		t.Fatalf("没有订阅的 d 不该有值，得 %v", used)
	}
	for id, n := range want {
		if used[id] != n {
			t.Fatalf("%s 已用 %d，期望 %d", names[id], used[id], n)
		}
	}
	if m, err := e.svc.TrafficUsed(ctx, nil); err != nil || len(m) != 0 {
		t.Fatalf("空输入应得空 map：%v %v", m, err)
	}
}
