package service

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// TestTopHitsPG 钉住安全中心首页的两张排行（2026-11-13）：只算命中规则的（观察、放行不算）、窗口外的不算，
// 账号排行把同一个人的几个令牌合在一起，认不出的令牌只计条数。
func TestTopHitsPG(t *testing.T) {
	e := newPGEnv(t)
	owner := e.user("owner-top@example.test")
	tokA, tokB, stray := TokenHash("top-token-a-00000000000000"), TokenHash("top-token-b-00000000000000"), TokenHash("top-token-stray-0000000000")
	e.svc.UseBlockedSubs(&blockSubs{valid: map[string]BlockedSub{tokA: {UserID: owner}, tokB: {UserID: owner}}})

	now := e.svc.clock()
	ev := func(ago time.Duration, verdict, ip, tok string) model.Event {
		return model.Event{At: now.Add(-ago), Scope: ScopeSubscription, Verdict: verdict, Reason: ReasonIPDeny, IP: ip, TokenHash: tok}
	}
	rows := []model.Event{
		ev(time.Minute, VerdictBlocked, "127.0.0.1", ""),
		ev(time.Minute, VerdictBlocked, "::1", ""),
		ev(time.Minute, VerdictBlocked, "::ffff:127.0.0.1", ""),
		ev(time.Minute, VerdictBlocked, "198.51.100.81", tokA),
		ev(2*time.Minute, VerdictBlocked, "198.51.100.81", tokB),
		ev(3*time.Minute, VerdictWouldBlock, "198.51.100.81", tokA),
		ev(4*time.Minute, VerdictChallenged, "198.51.100.82", ""),
		ev(5*time.Minute, VerdictBlocked, "198.51.100.82", stray),
		ev(6*time.Minute, VerdictObserve, "198.51.100.83", tokA), // 只观察，不算
		ev(30*time.Hour, VerdictBlocked, "198.51.100.84", tokA),  // 窗口外
	}
	if err := repo.New(testkit.DB(t)).InsertEvents(e.ctx, rows); err != nil {
		t.Fatal(err)
	}

	top, err := e.svc.TopHits(e.ctx, 24)
	if err != nil {
		t.Fatal(err)
	}
	if len(top.IPs) != 2 || top.IPs[0].IP != "198.51.100.81" || top.IPs[0].Hits != 3 || top.IPs[1].IP != "198.51.100.82" || top.IPs[1].Hits != 2 {
		t.Fatalf("IP 排行：%+v", top.IPs)
	}
	if len(top.Accounts) != 1 {
		t.Fatalf("账号排行：%+v", top.Accounts)
	}
	a := top.Accounts[0]
	if a.UserID != owner || a.Email != "owner-top@example.test" || a.Hits != 3 || a.Tokens != 2 || !a.Last.Equal(now.Add(-time.Minute)) {
		t.Fatalf("同一个人两个令牌应合在一起：%+v", a)
	}
	if top.UnknownTokenHits != 1 {
		t.Fatalf("认不出的令牌应计 1 条：%d", top.UnknownTokenHits)
	}

	if _, err := e.svc.TopHits(e.ctx, 0); !isCode(err, errs.ValidationFailed) {
		t.Fatalf("窗口越界应 422：%v", err)
	}
}
