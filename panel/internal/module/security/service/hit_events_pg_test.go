package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/module/security/repo"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// TestHitEventsAndOwnersPG 钉住两件事（2026-11-13，用户「拦截/告警/谁被封」）：
// 访问日志只并真拦下的三种处置（本应拦的不算），按来源 IP、按账号（经令牌哈希）都能筛；
// 拦截记录按令牌哈希标出令牌主人与邮箱，认不出的不标。
func TestHitEventsAndOwnersPG(t *testing.T) {
	e := newPGEnv(t)
	owner := e.user("owner-hit@example.test")
	other := e.user("other-hit@example.test")
	known, unknown := TokenHash("hit-known-token-0000000000"), TokenHash("hit-unknown-token-000000000")
	e.svc.UseBlockedSubs(&blockSubs{valid: map[string]BlockedSub{known: {UserID: owner}}})

	base := time.Date(2026, 11, 13, 8, 0, 0, 0, time.UTC)
	id := uuid.NewString()
	rows := []model.Event{
		{RequestID: &id, At: base.Add(4 * time.Minute), Scope: ScopeSubscription, Verdict: VerdictBlocked, Reason: ReasonIPDeny, IP: "198.51.100.61", UserAgent: "clash", TokenHash: known},
		{At: base.Add(3 * time.Minute), Scope: ScopeSubscription, Verdict: VerdictWouldBlock, Reason: ReasonIPDeny, IP: "198.51.100.61", TokenHash: known},
		{At: base.Add(2 * time.Minute), Scope: ScopeSubscription, Verdict: VerdictHoneypot, Reason: "score_honeypot", IP: "198.51.100.62", TokenHash: unknown},
		{At: base.Add(1 * time.Minute), Scope: ScopeSite, Verdict: VerdictChallenged, Reason: ReasonRateIP, IP: "198.51.100.63"},
	}
	if err := repo.New(testkit.DB(t)).InsertEvents(e.ctx, rows); err != nil {
		t.Fatal(err)
	}

	all, err := e.svc.HitEvents(e.ctx, HitQuery{IP: "", Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var mine []HitEvent
	for _, h := range all {
		if h.At.Before(base) {
			continue
		}
		mine = append(mine, h)
	}
	if len(mine) != 3 || mine[0].Verdict != VerdictBlocked || mine[1].Verdict != VerdictHoneypot || mine[2].Verdict != VerdictChallenged {
		t.Fatalf("只并真拦下的三种、按时间倒序：%+v", mine)
	}
	if mine[0].RequestID == nil || *mine[0].RequestID != id || mine[1].RequestID != nil || mine[2].RequestID != nil {
		t.Fatalf("样本编号不能和无编号的处置混淆：%+v", mine)
	}
	if mine[0].UserID == nil || *mine[0].UserID != owner || mine[1].UserID != nil || mine[2].UserID != nil {
		t.Fatalf("令牌主人标错：%+v", mine)
	}

	byIP, err := e.svc.HitEvents(e.ctx, HitQuery{IP: "198.51.100.62", Limit: 50})
	if err != nil || len(byIP) != 1 || byIP[0].Verdict != VerdictHoneypot {
		t.Fatalf("按来源 IP 筛：%+v %v", byIP, err)
	}
	byUser, err := e.svc.HitEvents(e.ctx, HitQuery{FilterUsers: true, UserIDs: []uuid.UUID{owner}, Limit: 50})
	if err != nil || len(byUser) != 1 || byUser[0].Reason != ReasonIPDeny {
		t.Fatalf("按账号筛（经令牌哈希）：%+v %v", byUser, err)
	}
	if none, err := e.svc.HitEvents(e.ctx, HitQuery{FilterUsers: true, UserIDs: []uuid.UUID{other}, Limit: 50}); err != nil || len(none) != 0 {
		t.Fatalf("别人名下没令牌，一条都不该有：%+v %v", none, err)
	}

	list, _, err := e.svc.ListEvents(e.ctx, EventFilter{IP: "198.51.100.61", Limit: 10})
	if err != nil || len(list) != 2 {
		t.Fatalf("拦截记录：%+v %v", list, err)
	}
	for _, ev := range list {
		if ev.UserID == nil || *ev.UserID != owner || ev.Email != "owner-hit@example.test" {
			t.Fatalf("拦截记录应标出令牌主人与邮箱：%+v", ev)
		}
	}
	other2, _, err := e.svc.ListEvents(e.ctx, EventFilter{IP: "198.51.100.62", Limit: 10})
	if err != nil || len(other2) != 1 || other2[0].UserID != nil || other2[0].Email != "" {
		t.Fatalf("认不出的令牌不标人：%+v %v", other2, err)
	}
}
