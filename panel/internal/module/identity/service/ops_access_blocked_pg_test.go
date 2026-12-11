package service

import (
	"context"
	"testing"
	"time"
)

// fakeBlocks 是 AccessBlocks 的测试替身：记下被问的条件，回固定的拦截记录。
type fakeBlocks struct {
	hits  []BlockedHit
	last  BlockedHitQuery
	calls int
}

func (f *fakeBlocks) BlockedHits(_ context.Context, q BlockedHitQuery) ([]BlockedHit, error) {
	f.calls++
	f.last = q
	return f.hits, nil
}

// TestPGAccessLogBlocked 钉住访问日志的「被拦截」一路（2026-11-13）：全部与「仅错误」带上它、blocked 分段只看它、
// 别的分段与别的结果不调；按账号筛时把账号交过去，行上补令牌主人的邮箱。
func TestPGAccessLogBlocked(t *testing.T) {
	e, ctx, fs := opsEnv(t)
	u1, _, _, _, _, actx := riskUsers(t, e, ctx, "ablk", "203.0.113.71")
	u1u, _ := e.svc.Get(ctx, u1)
	fs.fetches = nil
	now := time.Now().UTC()
	fb := &fakeBlocks{hits: []BlockedHit{
		{At: now.Add(-time.Minute), Scope: "subscription", Verdict: "blocked", Reason: "ip_deny", IP: "198.51.100.71", UserAgent: "clash", UserID: &u1},
		{At: now.Add(-2 * time.Minute), Scope: "site", Verdict: "challenged", Reason: "rate_ip", IP: "198.51.100.72"},
	}}
	e.svc.UseAccessBlocks(fb)

	items, err := e.svc.AccessLog(actx, AccessLogQuery{Category: "blocked"})
	if err != nil || len(items) != 2 {
		t.Fatalf("blocked 分段：len=%d err=%v", len(items), err)
	}
	if items[0].Category != "blocked" || items[0].Action != "guard.subscription" || items[0].Outcome != "blocked" || items[0].Reason != "ip_deny" || items[0].UserEmail != u1u.Email {
		t.Fatalf("第一行：%+v", items[0])
	}
	if items[1].UserID != nil || items[1].Action != "guard.site" {
		t.Fatalf("认不出的不标人：%+v", items[1])
	}

	if _, err := e.svc.AccessLog(actx, AccessLogQuery{User: u1.String()}); err != nil {
		t.Fatal(err)
	}
	if !fb.last.FilterUsers || len(fb.last.UserIDs) != 1 || fb.last.UserIDs[0] != u1 {
		t.Fatalf("按账号筛应把账号交过去：%+v", fb.last)
	}
	all, err := e.svc.AccessLog(actx, AccessLogQuery{Outcome: "error"})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, it := range all {
		if it.Category == "blocked" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("「仅错误」应带上被拦截的：%d", n)
	}

	before := fb.calls
	for _, q := range []AccessLogQuery{{Category: "login"}, {Category: "subscribe"}, {Category: "audit"}, {Outcome: "success"}, {Outcome: "denied"}} {
		if _, err := e.svc.AccessLog(actx, q); err != nil {
			t.Fatal(err)
		}
	}
	if fb.calls != before {
		t.Fatalf("别的分段与别的结果不该调：%d -> %d", before, fb.calls)
	}
	if blocked, err := e.svc.AccessLog(actx, AccessLogQuery{Category: "blocked", Outcome: "success"}); err != nil || len(blocked) != 0 {
		t.Fatalf("被拦截没有成功的：%+v %v", blocked, err)
	}
}
