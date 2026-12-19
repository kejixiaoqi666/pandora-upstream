package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

type fakeOnline struct {
	counts map[uuid.UUID]int
	err    error
	calls  int
	got    []uuid.UUID
}

func (f *fakeOnline) OnlineDeviceCounts(_ context.Context, ids []uuid.UUID) (map[uuid.UUID]int, error) {
	f.calls++
	f.got = append([]uuid.UUID(nil), ids...)
	if f.err != nil {
		return nil, f.err
	}
	return f.counts, nil
}

func TestMySubscriptionsOnlineDevicesPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	a := provision(t, e, ctx, user, planID, versionID, "")
	b := provision(t, e, ctx, user, planID, versionID, "")
	fake := &fakeOnline{counts: map[uuid.UUID]int{a.ID: 3}}
	e.svc.UseOnlineDeviceCounter(fake)
	mine, err := e.svc.MySubscriptions(userCtx(ctx, user))
	if err != nil {
		t.Fatal(err)
	}
	if len(mine.Subscriptions) != 2 {
		t.Fatalf("订阅数: %d", len(mine.Subscriptions))
	}
	for _, s := range mine.Subscriptions {
		switch s.ID {
		case a.ID:
			if s.OnlineDevices != 3 {
				t.Fatalf("a 在线数: %d", s.OnlineDevices)
			}
		case b.ID:
			if s.OnlineDevices != 0 {
				t.Fatalf("b 在线数: %d", s.OnlineDevices)
			}
		default:
			t.Fatalf("未知订阅 %s", s.ID)
		}
	}
	if fake.calls != 1 {
		t.Fatalf("调用次数: %d", fake.calls)
	}
	if len(fake.got) != 2 {
		t.Fatalf("入参 id 数: %d", len(fake.got))
	}
	seen := map[uuid.UUID]bool{fake.got[0]: true, fake.got[1]: true}
	if !seen[a.ID] || !seen[b.ID] {
		t.Fatalf("入参: %v", fake.got)
	}
}

func TestMySubscriptionsOnlineDevicesErrorPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	provision(t, e, ctx, user, planID, versionID, "")
	provision(t, e, ctx, user, planID, versionID, "")
	e.svc.UseOnlineDeviceCounter(&fakeOnline{err: errors.New("boom")})
	mine, err := e.svc.MySubscriptions(userCtx(ctx, user))
	if err != nil {
		t.Fatal(err)
	}
	if len(mine.Subscriptions) != 2 {
		t.Fatalf("订阅数: %d", len(mine.Subscriptions))
	}
	for _, s := range mine.Subscriptions {
		if s.OnlineDevices != 0 {
			t.Fatalf("%s 在线数应为 0: %d", s.ID, s.OnlineDevices)
		}
	}
}

func TestMySubscriptionsNoCounterPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	provision(t, e, ctx, user, planID, versionID, "")
	mine, err := e.svc.MySubscriptions(userCtx(ctx, user))
	if err != nil {
		t.Fatal(err)
	}
	if len(mine.Subscriptions) != 1 || mine.Subscriptions[0].OnlineDevices != 0 {
		t.Fatalf("%+v", mine)
	}
}

func TestSubscriptionsByIDsPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	user := newUser(t, e, ctx)
	planID, versionID := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	a := provision(t, e, ctx, user, planID, versionID, "")
	empty, err := e.svc.SubscriptionsByIDs(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) != 0 {
		t.Fatalf("空入参: %+v", empty)
	}
	m, err := e.svc.SubscriptionsByIDs(ctx, []uuid.UUID{a.ID, uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	if len(m) != 1 {
		t.Fatalf("结果数: %d", len(m))
	}
	sub, ok := m[a.ID]
	if !ok {
		t.Fatal("缺少 a")
	}
	if sub.UserID != a.UserID || sub.PlanID != a.PlanID || sub.PlanVersionID != a.PlanVersionID {
		t.Fatalf("字段: %+v vs %+v", sub, a)
	}
}

// 后台按在线设备排序的取值：名下生效订阅的设备数相加；过期的、分销的订阅不问、不算；计数读失败照实报错；没装配在线计数时全部按没有。
func TestOpsOnlineDevicesPG(t *testing.T) {
	e := newEnv(t)
	ctx := e.txCtx()
	now := time.Now().UTC().Truncate(time.Microsecond)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(1000)})

	if got, err := e.svc.OnlineDevices(ctx, []uuid.UUID{uuid.New()}); err != nil || len(got) != 0 {
		t.Fatalf("没装配在线计数应返回空：%v %v", got, err)
	}

	a, b, c := newUser(t, e, ctx), newUser(t, e, ctx), newUser(t, e, ctx)
	a1 := provision(t, e, ctx, a, plan, ver, "A1")
	a2 := provision(t, e, ctx, a, plan, ver, "A2")
	aRes := provision(t, e, ctx, a, plan, ver, "A-分销")
	e.exec(t, ctx, `UPDATE subscriptions SET reseller = true WHERE id = ?`, aRes.ID)
	bOld := provision(t, e, ctx, b, plan, ver, "B-旧")
	expireSetPeriod(t, e, ctx, bOld.ID, StatusExpired, now.Add(-48*time.Hour))
	// c 没有订阅

	fo := &fakeOnline{counts: map[uuid.UUID]int{a1.ID: 3, a2.ID: 4, aRes.ID: 50, bOld.ID: 9}}
	e.svc.UseOnlineDeviceCounter(fo)
	got, err := e.svc.OnlineDevices(ctx, []uuid.UUID{a, b, c})
	if err != nil {
		t.Fatal(err)
	}
	if got[a] != 7 || len(got) != 1 {
		t.Fatalf("应只有 a，两份自用生效订阅 3+4=7；得到 %v", got)
	}
	if fo.calls != 1 || len(fo.got) != 2 {
		t.Fatalf("应一次只问 a 的两份自用生效订阅：调用 %d 次，问了 %v", fo.calls, fo.got)
	}

	fo.err = errors.New("在线计数读失败")
	if _, err := e.svc.OnlineDevices(ctx, []uuid.UUID{a}); err == nil {
		t.Fatal("在线计数读失败应照实返回错误，不能当成全部为 0")
	}
}
