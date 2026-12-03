package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 分销商卖出的订阅按订阅单独算：客户各用各的、合起来 IP 很多，不该让分销商账号被判成「共享订阅」；
// 真被分享的那一份才单独被标出来，复核标记也按订阅记。
func TestRunBehaviorJudgesResellerSubscriptionsSeparately(t *testing.T) {
	e := newPGEnv(t)
	reseller := e.user("reseller@example.test")
	now := e.svc.clock()

	d := testkit.DB(t)
	mkSub := func() uuid.UUID {
		var raw string
		if err := d.Conn(e.ctx).Exec(`SET LOCAL session_replication_role = replica`).Error; err != nil {
			t.Fatal(err)
		}
		if err := d.Conn(e.ctx).Raw(`INSERT INTO subscriptions (user_id, plan_id, plan_version_id, current_period_start, current_period_end,
  snapshot_amount, snapshot_interval, snapshot_interval_count, reseller)
VALUES (?, gen_random_uuid(), gen_random_uuid(), now() - interval '1 day', now() + interval '30 days', 10, 'month', 1, true)
RETURNING id::text`, reseller).Scan(&raw).Error; err != nil {
			t.Fatal(err)
		}
		return uuid.MustParse(raw)
	}
	normalA, normalB, leaky := mkSub(), mkSub(), mkSub()

	var rows []FetchRow
	pull := func(sub uuid.UUID, ip, ua, family string, at time.Time) {
		u := reseller
		s := sub
		rows = append(rows, FetchRow{At: at, IP: ip, UserAgent: ua, Family: family, Result: "ok", UserID: &u, SubscriptionID: &s, Reseller: true})
	}
	// 两位正常客户：各自一两个网络、认得出的客户端
	pull(normalA, "198.51.100.101", "clash", "clash", now.Add(-5*time.Hour))
	pull(normalA, "198.51.100.101", "clash", "clash", now.Add(-2*time.Hour))
	pull(normalB, "198.51.100.102", "clash", "clash", now.Add(-4*time.Hour))
	// 一份被分享：一天里从 9 个不同网络用脚本客户端拉
	for i := 0; i < 9; i++ {
		pull(leaky, fmt.Sprintf("198.51.100.%d", 10+i), "curl/8.0", "curl", now.Add(-time.Duration(20-i)*time.Hour))
	}
	e.src.rows = rows
	e.src.subs = []ResellerSubFact{
		{SubscriptionID: normalA, OwnerID: reseller, Created: now.Add(-24 * time.Hour), Active: true},
		{SubscriptionID: normalB, OwnerID: reseller, Created: now.Add(-24 * time.Hour), Active: true},
		{SubscriptionID: leaky, OwnerID: reseller, Created: now.Add(-24 * time.Hour), Active: true},
	}
	// 上线前按汇总算出的旧判定还留在分销商账号上，这一轮要清掉
	if err := d.Conn(e.ctx).Exec(`INSERT INTO guard_verdicts (user_id, verdict, score, rules) VALUES (?, 'would_ban', 235, 11)`, reseller).Error; err != nil {
		t.Fatal(err)
	}

	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}

	accounts, _, err := e.svc.ListVerdicts(e.ctx, "", false, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range accounts {
		if v.UserID == reseller {
			t.Fatalf("分销商账号不该按汇总被判：%+v", v)
		}
	}

	subs, total, err := e.svc.ListSubVerdicts(e.ctx, "", true, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got *SubVerdictView
	for i := range subs {
		if subs[i].SubscriptionID == normalA || subs[i].SubscriptionID == normalB {
			t.Fatalf("正常客户的订阅不该被标：%+v", subs[i])
		}
		if subs[i].SubscriptionID == leaky {
			got = &subs[i]
		}
	}
	if got == nil || total < 1 || got.OwnerEmail != "reseller@example.test" || got.OwnerUserID != reseller {
		t.Fatalf("被分享的那份应单独标出，并带分销商：%+v", got)
	}
	codes := map[string]bool{}
	for _, h := range got.Hits {
		codes[h.Code] = true
	}
	if !codes[RuleSharedToken] || !codes[RuleMultiNetwork] {
		t.Fatalf("应命中共享订阅与多网络：%v", codes)
	}

	// 复核标记按订阅记，再跑一轮仍在，待处理里不再出现
	if err := e.svc.ReviewSubVerdict(e.ctx, leaky, CaseFalsePositive); err != nil {
		t.Fatal(err)
	}
	e.svc.now = func() time.Time { return time.Date(2026, 11, 3, 12, 10, 0, 0, time.UTC) }
	if err := e.svc.RunBehavior(e.ctx); err != nil {
		t.Fatal(err)
	}
	pending, _, _ := e.svc.ListSubVerdicts(e.ctx, "", true, 50, 0)
	for _, v := range pending {
		if v.SubscriptionID == leaky {
			t.Fatal("误报标记后不该再出现在待处理里")
		}
	}
	all, _, _ := e.svc.ListSubVerdicts(e.ctx, "", false, 50, 0)
	found := false
	for _, v := range all {
		if v.SubscriptionID == leaky {
			found = true
			if v.Review != CaseFalsePositive {
				t.Fatalf("复核标记应跨轮保留：%+v", v)
			}
		}
	}
	if !found {
		t.Fatal("被分享的那份判定应仍在")
	}
	if err := e.svc.ReviewSubVerdict(e.ctx, normalA, CaseConfirmed); !isCode(err, "not_found") {
		t.Fatalf("没有判定的订阅复核应回 404：%v", err)
	}
}
