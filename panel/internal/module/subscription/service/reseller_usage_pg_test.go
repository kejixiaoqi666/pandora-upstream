package service

import (
	"testing"
	"time"
)

func TestResellerUsageBoundaries(t *testing.T) {
	de := newDeliveryEnv(t, true)
	ctx := de.txCtx()
	owner := newUser(t, de.env, ctx)
	plan, version := newPlan(t, de.env, ctx)
	sub, err := de.svc.Provision(ctx, Provision{UserID: owner, PlanID: plan, PlanVersionID: version, Price: monthly(), Actor: Actor{Kind: ActorSystem}, Reseller: true})
	if err != nil {
		t.Fatal(err)
	}
	midnight := time.Date(2026, 11, 17, 16, 0, 0, 0, time.UTC)
	now := midnight.Add(time.Hour)
	de.svc.now = func() time.Time { return now }
	read := func() UsageDigest {
		t.Helper()
		d, e := de.svc.ResellerUsage(ctx, owner, sub.ID)
		if e != nil {
			t.Fatal(e)
		}
		return d
	}
	t.Run("北京时间与成功记录", func(t *testing.T) {
		start := midnight.AddDate(0, 0, -29)
		add := func(at time.Time, result string, ops bool) {
			t.Helper()
			de.exec(t, ctx, `INSERT INTO subscription_fetch_log(credential_id,subscription_id,ip_hash,ua_family,result,ops,fetched_at) SELECT id,subscription_id,decode(repeat('01',32),'hex'),'clash',?,?,? FROM subscription_credentials WHERE subscription_id=? AND status='active'`, result, ops, at, sub.ID)
		}
		before := midnight.Add(-time.Microsecond)
		last := midnight.Add(time.Minute)
		for _, at := range []time.Time{start.Add(-time.Microsecond), start, before, midnight, last} {
			add(at, FetchOK, false)
		}
		add(now, FetchOK, true)
		add(now, FetchRateLimited, false)
		d := read()
		if d.Today != "2026-11-18" || d.LastPull == nil || !d.LastPull.Equal(last) || len(d.Days) != 3 {
			t.Fatalf("摘要时间或天数不符：%+v", d)
		}
		want := []ResellerUsageDay{{"2026-11-18", 2, midnight, last}, {"2026-11-17", 1, before, before}, {"2026-10-20", 1, start, start}}
		for i, w := range want {
			got := d.Days[i]
			if got.Day != w.Day || got.Count != w.Count || !got.First.Equal(w.First) || !got.Last.Equal(w.Last) {
				t.Fatalf("第 %d 行：得到 %+v，期望 %+v", i, got, w)
			}
		}
	})
	t.Run("有效设备上限", func(t *testing.T) {
		admin := adminCtx(ctx, newUser(t, de.env, ctx))
		for _, step := range []struct {
			limit *int
			want  int
		}{{nil, 3}, {intp(8), 8}, {intp(0), 0}, {nil, 3}} {
			if err := de.svc.AdminSetDeviceLimit(admin, sub.ID, step.limit); err != nil {
				t.Fatal(err)
			}
			if got := read().Limit; got == nil || *got != step.want {
				t.Fatalf("期望上限 %d，得到 %v", step.want, got)
			}
		}
	})
}
