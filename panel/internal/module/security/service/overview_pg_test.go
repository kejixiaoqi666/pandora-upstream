package service

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// TestOverviewWindowCoversLastHoursPG 钉住订阅与网站防御看板「最近 N 小时」的口径（2026-12-01）：
// 窗口起点 = (现在 − N 小时) 落到整点，盖住最近 N×60 分钟；趋势从起点那一小时排到当前小时，共 N+1 根。
// 旧口径只从当前整点往回数 N−1 小时，整点刚过时 hours=1 只剩几秒，上一小时末尾的请求看不到（guard_e2e 第 2 段时红时绿）。
func TestOverviewWindowCoversLastHoursPG(t *testing.T) {
	e := newPGEnv(t)
	now := time.Date(2026, 11, 3, 9, 0, 6, 0, time.UTC) // 整点刚过 6 秒
	prev := now.Truncate(time.Hour).Add(-time.Hour)     // 08:00 那一小时
	// 已落库的：08:00 那小时 3 次放行；07:00 那小时 5 次，在 1 小时窗口外、2 小时窗口内
	if err := e.svc.repo.AddHourly(e.ctx, []model.Hourly{
		{Hour: prev, Scope: ScopeSubscription, Verdict: VerdictPass, N: 3},
		{Hour: prev.Add(-time.Hour), Scope: ScopeSubscription, Verdict: VerdictPass, N: 5},
	}); err != nil {
		t.Fatal(err)
	}
	// 还在内存里没落库的：08:59:58 一次本应拦
	clockAt(e.svc, prev.Add(59*time.Minute+58*time.Second))
	e.svc.count(ScopeSite, VerdictWouldBlock, "ip_deny")
	clockAt(e.svc, now)

	for _, c := range []struct {
		hours int
		pass  int64
		first time.Time
	}{
		{1, 3, prev},
		{2, 8, prev.Add(-time.Hour)},
	} {
		ov, err := e.svc.Overview(e.ctx, c.hours)
		if err != nil {
			t.Fatal(err)
		}
		sub, site := ov.Scope[ScopeSubscription], ov.Scope[ScopeSite]
		if sub.Totals.Pass != c.pass {
			t.Errorf("hours=%d：订阅放行应为 %d，得到 %d", c.hours, c.pass, sub.Totals.Pass)
		}
		if site.Totals.WouldBlock != 1 || site.Reasons["ip_deny"] != 1 {
			t.Errorf("hours=%d：上一小时末尾的内存计数应算进来：%+v %v", c.hours, site.Totals, site.Reasons)
		}
		for name, ss := range map[string]ScopeStats{"订阅": sub, "网站": site} {
			if len(ss.Trend) != c.hours+1 {
				t.Fatalf("hours=%d：%s趋势应有 %d 根柱，得到 %d", c.hours, name, c.hours+1, len(ss.Trend))
			}
			if !ss.Trend[0].Hour.Equal(c.first) || !ss.Trend[c.hours].Hour.Equal(now.Truncate(time.Hour)) {
				t.Errorf("hours=%d：%s趋势应从 %v 排到 %v，得到 %v … %v", c.hours, name, c.first, now.Truncate(time.Hour), ss.Trend[0].Hour, ss.Trend[c.hours].Hour)
			}
		}
		if got := sub.Trend[c.hours-1].Pass; got != 3 {
			t.Errorf("hours=%d：08:00 那根柱应有 3 次放行，得到 %d", c.hours, got)
		}
	}
}
