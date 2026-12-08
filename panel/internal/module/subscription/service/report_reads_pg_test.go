package service

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestReportSubscriptionCountsPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	planID, verID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(gib)})
	now := time.Now().UTC().Truncate(time.Microsecond)
	expiringBefore := now.Add(7 * 24 * time.Hour)
	createdSince := now.Add(-7 * 24 * time.Hour)

	c0, err := e.svc.ReportSubscriptionCounts(ctx, now, expiringBefore, createdSince)
	if err != nil {
		t.Fatal(err)
	}

	u1 := newUser(t, e, ctx)
	sExp := provision(t, e, ctx, u1, planID, verID, "快到期")
	expireSetPeriod(t, e, ctx, sExp.ID, StatusActive, now.Add(3*24*time.Hour))

	u2 := newUser(t, e, ctx)
	sFar := provision(t, e, ctx, u2, planID, verID, "远期")
	expireSetPeriod(t, e, ctx, sFar.ID, StatusActive, now.Add(30*24*time.Hour))

	u3 := newUser(t, e, ctx)
	sDead := provision(t, e, ctx, u3, planID, verID, "已过期")
	expireSetPeriod(t, e, ctx, sDead.ID, StatusExpired, now.Add(-time.Hour))

	c1, err := e.svc.ReportSubscriptionCounts(ctx, now, expiringBefore, createdSince)
	if err != nil {
		t.Fatal(err)
	}
	if d := c1.Live - c0.Live; d != 2 {
		t.Fatalf("Live 相对 c0 应 +2，得 %d (c0=%d c1=%d)", d, c0.Live, c1.Live)
	}
	if d := c1.Expiring - c0.Expiring; d != 1 {
		t.Fatalf("Expiring 相对 c0 应 +1，得 %d", d)
	}
	if d := c1.NotLive - c0.NotLive; d != 1 {
		t.Fatalf("NotLive 相对 c0 应 +1，得 %d", d)
	}
	if d := c1.NewLive - c0.NewLive; d != 2 {
		t.Fatalf("NewLive 相对 c0 应 +2，得 %d", d)
	}
}

func TestLiveSubscriptionCountsPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	planA, verA := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(gib)})
	planB, verB := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(gib)})
	planC, _ := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(gib)})
	now := time.Now().UTC().Truncate(time.Microsecond)

	// A：两份生效（同一用户名下两份也各算）+ 一份已过期；B：一份生效；C：没有订阅
	u1 := newUser(t, e, ctx)
	provision(t, e, ctx, u1, planA, verA, "a1")
	provision(t, e, ctx, u1, planA, verA, "a2")
	u2 := newUser(t, e, ctx)
	dead := provision(t, e, ctx, u2, planA, verA, "a-dead")
	expireSetPeriod(t, e, ctx, dead.ID, StatusExpired, now.Add(-time.Hour))
	provision(t, e, ctx, u2, planB, verB, "b1")

	m, err := e.svc.LiveSubscriptionCounts(ctx, []uuid.UUID{planA, planB, planC})
	if err != nil {
		t.Fatal(err)
	}
	if m[planA] != 2 || m[planB] != 1 {
		t.Fatalf("生效订阅数不对: %v", m)
	}
	if _, ok := m[planC]; ok {
		t.Fatalf("没有订阅的套餐不该在结果里: %v", m)
	}
	empty, err := e.svc.LiveSubscriptionCounts(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("空入参应空 map，得 %v %v", empty, err)
	}
}

func TestOwnersBySubscriptionPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	planID, verID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(gib)})

	uA := newUser(t, e, ctx)
	sA := provision(t, e, ctx, uA, planID, verID, "a")
	uB := newUser(t, e, ctx)
	sB := provision(t, e, ctx, uB, planID, verID, "b")
	ghost := uuid.New()

	m, err := e.svc.OwnersBySubscription(ctx, []uuid.UUID{sA.ID, sB.ID, ghost})
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 2 {
		t.Fatalf("map 应恰好两项，得 %d: %v", len(m), m)
	}
	if m[sA.ID] != uA || m[sB.ID] != uB {
		t.Fatalf("主人不对: %v", m)
	}

	empty, err := e.svc.OwnersBySubscription(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("空切片应空 map，得 %#v", empty)
	}
}

func TestActiveUsersByDayPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	planID, verID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(gib)})
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 5, 10, 0, 0, 0, 0, loc)
	to := time.Date(2026, 5, 12, 0, 0, 0, 0, loc)
	fetchAt := time.Date(2026, 5, 10, 12, 0, 0, 0, loc)

	uA := newUser(t, e, ctx)
	sA1 := provision(t, e, ctx, uA, planID, verID, "a1")
	sA2 := provision(t, e, ctx, uA, planID, verID, "a2")
	uB := newUser(t, e, ctx)
	sB := provision(t, e, ctx, uB, planID, verID, "b")

	credOf := func(subID uuid.UUID) uuid.UUID {
		var credID uuid.UUID
		if err := e.row(ctx, `SELECT id FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, subID).Scan(&credID); err != nil {
			t.Fatalf("读凭据 %s: %v", subID, err)
		}
		return credID
	}
	insertFetch := func(credID, subID uuid.UUID, at time.Time) {
		e.exec(t, ctx, `INSERT INTO subscription_fetch_log (credential_id, subscription_id, ip_hash, ua_family, result, fetched_at)
			VALUES (?, ?, ?, 'clash', ?, ?)`, credID, subID, bytes.Repeat([]byte{0x01}, 32), FetchOK, at)
	}
	insertFetch(credOf(sA1.ID), sA1.ID, fetchAt)
	insertFetch(credOf(sA2.ID), sA2.ID, fetchAt)

	e.exec(t, ctx, `INSERT INTO subscription_usage_daily (subscription_id, day, bytes) VALUES (?, '2026-05-10'::date, ?)`, sB.ID, 100)
	e.exec(t, ctx, `INSERT INTO subscription_usage_daily (subscription_id, day, bytes) VALUES (?, '2026-05-11'::date, 0)`, sA1.ID)

	list, err := e.svc.ActiveUsersByDay(ctx, from, to)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Day != "2026-05-10" || list[0].Users != 2 {
		t.Fatalf("活跃用户按日: %+v", list)
	}
}

// 订阅拉取按时段计数：第 k 段是 (end − k 天 − 6 小时, end − k 天]，只数成功、非运维的拉取。时间放在 2001 年，避开别的用例的数据。
func TestFetchWindowsPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	planID, verID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(gib)})
	sub := provision(t, e, ctx, newUser(t, e, ctx), planID, verID, "窗口")
	end := time.Date(2001, 1, 8, 12, 0, 0, 0, time.UTC)
	add := func(at time.Time, result string, ops bool) {
		t.Helper()
		e.exec(t, ctx, `INSERT INTO subscription_fetch_log (credential_id, subscription_id, ip_hash, ua_family, result, ops, fetched_at)
			SELECT id, subscription_id, decode(repeat('01', 32), 'hex'), 'clash', ?, ?, ? FROM subscription_credentials
			 WHERE subscription_id = ? AND status = 'active'`, result, ops, at, sub.ID)
	}
	day := 24 * time.Hour
	add(end, FetchOK, false)                                    // k=0：右端点算
	add(end.Add(-6*time.Hour+time.Microsecond), FetchOK, false) // k=0：左端点之后一微秒算
	add(end.Add(-6*time.Hour), FetchOK, false)                  // 左端点不算
	add(end.Add(-time.Hour), FetchOK, true)                     // 运维拉取不算
	add(end.Add(-2*time.Hour), FetchRateLimited, false)         // 没成功不算
	add(end.Add(-day-3*time.Hour), FetchOK, false)              // k=1
	add(end.Add(-day-7*time.Hour), FetchOK, false)              // 两段之间，不算
	add(end.Add(time.Second), FetchOK, false)                   // 晚于 end，不算
	got, err := e.svc.FetchWindows(ctx, end, 6*time.Hour, 2)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{2, 1, 0}; !slices.Equal(got, want) {
		t.Fatalf("按时段计数 %v，想要 %v", got, want)
	}
}
