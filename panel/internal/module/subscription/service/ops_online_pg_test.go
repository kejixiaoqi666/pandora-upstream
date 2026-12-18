package service

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

// 按在线设备排序的取值：名下生效订阅的设备数相加，过期的订阅不问、不算；没装配在线计数时全部按没有。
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
	expireSetPeriod(t, e, ctx, a1.ID, StatusActive, now.Add(48*time.Hour))
	a2 := provision(t, e, ctx, a, plan, ver, "A2")
	expireSetPeriod(t, e, ctx, a2.ID, StatusActive, now.Add(48*time.Hour))
	bOld := provision(t, e, ctx, b, plan, ver, "B-旧")
	expireSetPeriod(t, e, ctx, bOld.ID, StatusExpired, now.Add(-48*time.Hour))
	// c 没有订阅

	fo := &fakeOnline{counts: map[uuid.UUID]int{a1.ID: 3, a2.ID: 2, bOld.ID: 9}}
	e.svc.UseOnlineDeviceCounter(fo)
	got, err := e.svc.OnlineDevices(ctx, []uuid.UUID{a, b, c})
	if err != nil {
		t.Fatal(err)
	}
	if got[a] != 5 || len(got) != 1 {
		t.Fatalf("应只有 a，两份生效订阅 3+2=5；得到 %v", got)
	}
	// fakeOnline（online_devices_pg_test.go）记下最近一次被问到的订阅 id
	for _, id := range fo.got {
		if id == bOld.ID {
			t.Fatal("过期的订阅不该去问在线计数")
		}
	}
}
