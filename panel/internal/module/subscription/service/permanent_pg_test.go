package service

import (
	"testing"
	"time"
)

// 永久由价格决定：一次性价没有有效天数才是永久，订阅价与有天数的一次性价都不是。
func TestPermanentFor(t *testing.T) {
	days := func(n int) *int { return &n }
	cases := []struct {
		name string
		p    PriceSnapshot
		want bool
	}{
		{"一次性无天数", PriceSnapshot{Interval: "one_time", IntervalCount: 1}, true},
		{"一次性 0 天", PriceSnapshot{Interval: "one_time", IntervalCount: 1, ValidityDays: days(0)}, true},
		{"一次性 30 天", PriceSnapshot{Interval: "one_time", IntervalCount: 1, ValidityDays: days(30)}, false},
		{"订阅月付", PriceSnapshot{Interval: "month", IntervalCount: 1}, false},
		{"订阅年付", PriceSnapshot{Interval: "year", IntervalCount: 1}, false},
	}
	for _, c := range cases {
		if got := PermanentFor(c.p); got != c.want {
			t.Errorf("%s：PermanentFor = %v，期望 %v", c.name, got, c.want)
		}
	}
}

// 叠加：原来永久保持原期末与永久；原来有期限、叠加永久价 → 变永久，期末落哨兵；两边都有期限 → 顺延天数，不永久。
func TestStackEndAndPermanent(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	d30 := 30
	limited := PriceSnapshot{Interval: "one_time", IntervalCount: 1, ValidityDays: &d30}
	forever := PriceSnapshot{Interval: "one_time", IntervalCount: 1}
	sentinel := AddInterval(now.AddDate(0, 0, -5), "one_time", 1)

	if end := StackEnd(sentinel, true, now, limited); !end.Equal(sentinel) || !StackPermanent(true, limited) {
		t.Fatalf("原来永久：期末 %s、永久 %v", end, StackPermanent(true, limited))
	}
	if end := StackEnd(now.AddDate(0, 0, 10), false, now, forever); !StackPermanent(false, forever) || !end.After(now.AddDate(50, 0, 0)) {
		t.Fatalf("叠加永久价应落哨兵：%s", end)
	}
	if end := StackEnd(now.AddDate(0, 0, 10), false, now, limited); StackPermanent(false, limited) || !end.Equal(now.AddDate(0, 0, 40)) {
		t.Fatalf("两边都有期限应顺延 30 天：%s", end)
	}
}

// 永久是订阅上的标记，与套餐类型无关：迁入时旧站没有到期时间的订阅套餐用户也能是永久。
// 开通按价格定；标记与期末哨兵互相约束（库里 CHECK）；后台改到期把它改回有期限、同时清掉标记。
func TestPermanentFlagPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	admin := newUser(t, e, ctx)
	actx := adminCtx(ctx, admin)

	otPlan, otVersion := newOneTimePlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodTotal, i64(50 * gib)})
	days := 30
	if sub := provisionOneTime(t, e, ctx, user, otPlan, otVersion, &days); sub.Permanent {
		t.Fatal("一次性 30 天不该是永久")
	}
	if sub := provisionOneTime(t, e, ctx, user, otPlan, otVersion, nil); !sub.Permanent {
		t.Fatal("一次性无天数应是永久")
	}

	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	sub := provision(t, e, ctx, user, planID, versionID, "")
	if sub.Permanent {
		t.Fatal("订阅月付不该是永久")
	}

	// 订阅套餐的永久用户（数据修复写成的）：期末落哨兵、标记为真
	e.exec(t, ctx, `UPDATE subscriptions SET current_period_end = current_period_start + interval '100 years', permanent = true WHERE id = ?`, sub.ID)
	us, err := e.svc.ByUser(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, s := range us.Subscriptions {
		if s.ID == sub.ID {
			found = true
			if !s.Permanent {
				t.Fatal("订阅套餐的永久用户应显示永久")
			}
		}
	}
	if !found {
		t.Fatal("没读到订阅")
	}

	// 后台把它改回有期限：到期改过去、标记同时清掉
	newEnd := time.Now().UTC().AddDate(0, 0, 90).Truncate(time.Microsecond)
	if _, err := e.svc.AdminSetPeriodEnd(actx, sub.ID, newEnd, "永久改回有期限测试"); err != nil {
		t.Fatal(err)
	}
	got, err := e.svc.Get(ctx, sub.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Permanent || !got.PeriodEnd.Equal(newEnd) {
		t.Fatalf("改到期后应不再永久：%+v", got)
	}

	// 库里的 CHECK：没落哨兵的订阅不能标永久（放在最后，违反约束会让事务中止）
	if err := e.rawExec(ctx, `UPDATE subscriptions SET permanent = true WHERE id = ?`, sub.ID); err == nil {
		t.Fatal("期末不在哨兵区间的订阅标永久，应被 CHECK 挡住")
	}
}

// 注销账号把生效中的订阅截到现在：永久订阅的期末不再在哨兵区间，标记要一起清掉，否则违反库里的 CHECK。
func TestPermanentClearedOnClosePG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	sub := provision(t, e, ctx, user, planID, versionID, "")
	e.exec(t, ctx, `UPDATE subscriptions SET current_period_end = current_period_start + interval '100 years', permanent = true WHERE id = ?`, sub.ID)
	if _, err := e.svc.CloseUserSubscriptions(ctx, user, "永久订阅注销测试"); err != nil {
		t.Fatalf("注销永久订阅: %v", err)
	}
	got, err := e.svc.Get(ctx, sub.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.Permanent || got.Status != StatusExpired {
		t.Fatalf("注销后应过期且不再永久：%+v", got)
	}
}
