package service

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// 每日额度：同一令牌超过上限的那次起命中 daily_quota；别的令牌不受影响；令牌放行名单整体豁免；没接 Redis 不计不拦。
func TestDailyQuota(t *testing.T) {
	mr := miniredis.RunT(t)
	allowTok := model.Rule{Kind: KindToken, Action: ActionAllow, Scope: ScopeSubscription, Value: TokenHash("vip-token")}
	s := New(nil, nil, nil)
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, SubDailyPullLimit: 3}, []model.Rule{allowTok}))
	s.now = func() time.Time { return time.Date(2026, 11, 3, 10, 30, 0, 0, time.UTC) }
	s.UseRedis(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	ctx := context.Background()
	for i := 1; i <= 3; i++ {
		if d := s.Check(ctx, ScopeSubscription, "198.51.100.1", "clash", "tok-a"); d != DecisionPass {
			t.Fatalf("第 %d 次应放行：%s", i, d)
		}
	}
	if d := s.Check(ctx, ScopeSubscription, "198.51.100.1", "clash", "tok-a"); d != DecisionBlock {
		t.Fatalf("第 4 次应拦：%s", d)
	}
	if ev := <-s.events; ev.Reason != ReasonDailyQuota {
		t.Fatalf("原因应为 daily_quota：%+v", ev)
	}
	if d := s.Check(ctx, ScopeSubscription, "198.51.100.1", "clash", "tok-b"); d != DecisionPass {
		t.Fatalf("别的令牌不受影响：%s", d)
	}
	for i := 0; i < 5; i++ {
		if d := s.Check(ctx, ScopeSubscription, "198.51.100.1", "clash", "vip-token"); d != DecisionPass {
			t.Fatalf("放行名单里的令牌不计额度：%s", d)
		}
	}
	// 网站范围不计额度
	if d := s.Check(ctx, ScopeSite, "198.51.100.1", "browser", ""); d != DecisionPass {
		t.Fatalf("网站范围不受额度影响：%s", d)
	}
	// 键按北京时间的天：UTC 10:30 = 北京 18:30，同一天
	if got := mr.Keys(); len(got) != 2 || got[0][:20] != "guard:daily:20261103" {
		t.Fatalf("Redis 键不对：%v", got)
	}

	noRedis := New(nil, nil, nil)
	noRedis.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, SubDailyPullLimit: 1}, nil))
	for i := 0; i < 3; i++ {
		if d := noRedis.Check(ctx, ScopeSubscription, "198.51.100.1", "clash", "tok-a"); d != DecisionPass {
			t.Fatalf("没接 Redis 应不计不拦：%s", d)
		}
	}
}

// 计数：同一来源网络在窗口内到阈值只入队一次；窗口过了重新数；IPv6 同一 /64 算一个来源。
func TestBanTrackerThresholdOnce(t *testing.T) {
	tr := newBanTracker()
	t0 := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	for i := 1; i < 3; i++ {
		if _, ok := tr.note("198.51.100.9", "198.51.100.9", ReasonRateIP, 3, t0); ok {
			t.Fatalf("第 %d 次不该到阈值", i)
		}
	}
	c, ok := tr.note("198.51.100.9", "198.51.100.9", "", 3, t0)
	if !ok || c.n != 3 || c.reason != ReasonRateIP {
		t.Fatalf("第 3 次应入队且保留最近的原因：%+v %v", c, ok)
	}
	if _, ok := tr.note("198.51.100.9", "198.51.100.9", ReasonRateIP, 3, t0); ok {
		t.Fatal("同一窗口只入队一次")
	}
	later := t0.Add(autoBanWindow + time.Second)
	for i := 1; i <= 3; i++ {
		_, ok = tr.note("198.51.100.9", "198.51.100.9", ReasonRateIP, 3, later)
	}
	if !ok {
		t.Fatal("新窗口到阈值应再入队")
	}
}

// 热路径：开关关着什么都不记；开着时猜链接（NoteDenied）与计入的命中原因累计，到阈值入队；每日额度与机房来源不计。
func TestNoteBadOnlyWhenEnabled(t *testing.T) {
	ctx := context.Background()
	off := New(nil, nil, nil)
	off.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, SubEnumLimit: 5}, nil))
	for i := 0; i < 100; i++ {
		off.NoteDenied(ctx, "198.51.100.9", "nope-token")
	}
	if len(off.banQueue) != 0 {
		t.Fatal("开关关着不该入队")
	}

	on := New(nil, nil, nil)
	on.snap.Store(buildSnapshot(model.Settings{Mode: ModeMonitor, AutoBan: true, AutoBanHits: 5, AutoBanMinutes: 60}, nil))
	on.now = func() time.Time { return time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC) }
	for i := 0; i < 4; i++ {
		on.NoteDenied(ctx, "2001:db8::"+string(rune('1'+i)), "nope-token")
	}
	if len(on.banQueue) != 0 {
		t.Fatal("4 次不该到阈值")
	}
	on.NoteDenied(ctx, "2001:db8::99", "nope-token")
	if len(on.banQueue) != 1 {
		t.Fatal("同一 /64 第 5 次应入队")
	}
	c := <-on.banQueue
	if c.src != "2001:db8::/64" || c.ip != "2001:db8::99" {
		t.Fatalf("候选按 /64 记来源、留最近的完整地址：%+v", c)
	}
	for r := range autoBanCounts {
		if r == ReasonDailyQuota || r == ReasonDatacenterIP {
			t.Fatalf("%s 不该累计到自动封禁", r)
		}
	}
}

// 自动封禁的名单条目在快照里单独成集合：命中原因是 auto_ban；放行名单压过它；手加的拦截照旧是 ip_deny。
func TestAutoBanRuleInSnapshot(t *testing.T) {
	until := time.Date(2026, 11, 3, 11, 0, 0, 0, time.UTC)
	auto := model.Rule{Kind: KindIP, Action: ActionDeny, Scope: ScopeSubscription, Value: "198.51.100.9", Source: RuleSourceAuto, ExpiresAt: &until}
	manual := rule(KindIP, ActionDeny, ScopeSubscription, "198.51.100.10")
	allow := rule(KindIP, ActionAllow, ScopeAll, "198.51.100.11")
	auto2 := auto
	auto2.Value = "198.51.100.11"
	s := newTestService(ModeEnforce, 0, nil, auto, manual, allow, auto2)
	ctx := context.Background()
	if d := s.Check(ctx, ScopeSubscription, "198.51.100.9", "clash", "t"); d != DecisionBlock {
		t.Fatalf("自动封禁的来源应拦：%s", d)
	}
	if ev := <-s.events; ev.Reason != ReasonAutoBan {
		t.Fatalf("原因应为 auto_ban：%+v", ev)
	}
	if d := s.Check(ctx, ScopeSubscription, "198.51.100.10", "clash", "t"); d != DecisionBlock {
		t.Fatalf("手加拦截应拦：%s", d)
	}
	if ev := <-s.events; ev.Reason != ReasonIPDeny {
		t.Fatalf("手加拦截原因应为 ip_deny：%+v", ev)
	}
	if d := s.Check(ctx, ScopeSubscription, "198.51.100.11", "clash", "t"); d != DecisionPass {
		t.Fatalf("放行名单压过自动封禁：%s", d)
	}
	// 自动封禁只管订阅范围
	if d := s.Check(ctx, ScopeSite, "198.51.100.9", "browser", ""); d != DecisionPass {
		t.Fatalf("网站范围不受自动封禁影响：%s", d)
	}
}
