package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
)

// keyLimiter 记下每次限流用的键，放行一切。
type keyLimiter struct {
	mu   sync.Mutex
	keys []string
}

func (k *keyLimiter) Allow(_ context.Context, _ ratelimit.Rule, key string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.keys = append(k.keys, key)
	return nil
}

// 按来源 IP 的限流键必须把 IPv6 归到 /64：同一 /64 里换地址不能换到新的额度。
func TestRateLimitKeyCollapsesIPv6To64(t *testing.T) {
	lim := &keyLimiter{}
	s := newTestService(ModeEnforce, 30, lim)
	ctx := context.Background()
	s.Check(ctx, ScopeSubscription, "2001:db8:1:2:aaaa:bbbb:cccc:dddd", "clash", "tok-a-aaaaaaaa")
	s.Check(ctx, ScopeSubscription, "2001:db8:1:2::9", "clash", "tok-a-aaaaaaaa")
	s.Check(ctx, ScopeSubscription, "203.0.113.9", "clash", "tok-a-aaaaaaaa")
	want := []string{"2001:db8:1:2::/64", "2001:db8:1:2::/64", "203.0.113.9"}
	if len(lim.keys) != len(want) {
		t.Fatalf("限流键 %v，应为 %v", lim.keys, want)
	}
	for i := range want {
		if lim.keys[i] != want[i] {
			t.Fatalf("限流键 %v，应为 %v", lim.keys, want)
		}
	}
}

// 猜链接计数同理：同一 /64 里换地址试令牌，合计算一个来源。
func TestEnumCountsIPv6By64(t *testing.T) {
	s := New(nil, nil, nil)
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, SubEnumLimit: 3}, nil))
	s.now = func() time.Time { return t0 }
	ctx := context.Background()
	s.NoteDenied(ctx, "2001:db8:1:2::1", "guess-token-0001")
	s.NoteDenied(ctx, "2001:db8:1:2::2", "guess-token-0002")
	s.NoteDenied(ctx, "2001:db8:1:2:ffff::3", "guess-token-0003")
	if got := s.Check(ctx, ScopeSubscription, "2001:db8:1:2::99", "clash", "tok-a-aaaaaaaa"); got != DecisionBlock {
		t.Fatalf("同一 /64 里换地址试了 3 个令牌应判猜链接，得到 %q", got)
	}
	if got := s.Check(ctx, ScopeSubscription, "2001:db8:9:9::1", "clash", "tok-a-aaaaaaaa"); got != DecisionPass {
		t.Fatalf("别的 /64 不受影响，得到 %q", got)
	}
}

// UA 可以伪造：UA 放行只豁免 UA 相关的判定，不能绕过 IP 黑名单、限流、来源网络与评分里的来源分。
func TestUAAllowDoesNotBypassNonUAChecks(t *testing.T) {
	ctx := context.Background()
	uaAllow := rule(KindUA, ActionAllow, ScopeAll, "mycli")

	ipDeny := newTestService(ModeEnforce, 0, nil, uaAllow, rule(KindIP, ActionDeny, ScopeAll, "203.0.113.0/24"))
	if ipDeny.Check(ctx, ScopeSubscription, "203.0.113.5", "mycli/1.0", "tok-a-aaaaaaaa") != DecisionBlock {
		t.Fatal("伪造放行 UA 不该绕过 IP 黑名单")
	}
	if rl := newTestService(ModeEnforce, 30, fakeLimiter{deny: true}, uaAllow); rl.Check(ctx, ScopeSubscription, "1.1.1.1", "mycli/1.0", "tok-a-aaaaaaaa") != DecisionBlock {
		t.Fatal("伪造放行 UA 不该绕过按 IP 限流")
	}
	tokDeny := newTestService(ModeEnforce, 0, nil, uaAllow, rule(KindToken, ActionDeny, ScopeSubscription, "leaked-token-value"))
	if tokDeny.Check(ctx, ScopeSubscription, "1.1.1.1", "mycli/1.0", "leaked-token-value") != DecisionBlock {
		t.Fatal("伪造放行 UA 不该绕过令牌黑名单")
	}
	dc := ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, ASName: "EXAMPLE-CLOUD"}
	cls := New(nil, nil, nil)
	cls.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, BlockDatacenter: true}, []model.Rule{uaAllow}))
	cls.UseIPClass(fakeClass{dc})
	if cls.Check(ctx, ScopeSubscription, "1.1.1.1", "mycli/1.0", "tok-a-aaaaaaaa") != DecisionBlock {
		t.Fatal("伪造放行 UA 不该绕过机房来源判定")
	}
	// 评分：来源分照算，UA 分不算
	sc := New(nil, nil, nil)
	sc.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, ScoreBlock: 30}, []model.Rule{uaAllow}))
	sc.UseIPClass(fakeClass{dc})
	if sc.Check(ctx, ScopeSubscription, "1.1.1.1", "mycli/1.0", "tok-a-aaaaaaaa") != DecisionBlock {
		t.Fatal("机房来源分 40 应到拦截线 30，UA 放行不能抹掉它")
	}
	uaOnly := New(nil, nil, nil)
	uaOnly.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, ScoreBlock: 10}, []model.Rule{uaAllow}))
	if uaOnly.Check(ctx, ScopeSubscription, "1.1.1.1", "mycli/1.0", "tok-a-aaaaaaaa") != DecisionPass {
		t.Fatal("放行的 UA 不该再因 UA 认不出而加分")
	}
}

// 放行 UA 仍然豁免 UA 黑名单（同一个关键词两边都命中时放行优先，保持原有口径）。
func TestUAAllowStillBeatsUADeny(t *testing.T) {
	s := newTestService(ModeEnforce, 0, nil,
		rule(KindUA, ActionAllow, ScopeAll, "mycli"), rule(KindUA, ActionDeny, ScopeAll, "cli"))
	if s.Check(context.Background(), ScopeSubscription, "1.1.1.1", "mycli/1.0", "tok-a-aaaaaaaa") != DecisionPass {
		t.Fatal("UA 放行应压过 UA 黑名单")
	}
}

// IP 放行与令牌放行不可伪造，仍然整体放行。
func TestIPAndTokenAllowStillBypassEverything(t *testing.T) {
	ctx := context.Background()
	s := newTestService(ModeEnforce, 30, fakeLimiter{deny: true},
		rule(KindIP, ActionAllow, ScopeAll, "198.51.100.7"), rule(KindToken, ActionAllow, ScopeSubscription, "vip-token-value"),
		rule(KindUA, ActionDeny, ScopeAll, "badbot"))
	if s.Check(ctx, ScopeSubscription, "198.51.100.7", "badbot", "tok-a-aaaaaaaa") != DecisionPass {
		t.Fatal("IP 放行应整体放行")
	}
	if s.Check(ctx, ScopeSubscription, "1.1.1.1", "badbot", "vip-token-value") != DecisionPass {
		t.Fatal("令牌放行应整体放行")
	}
}
