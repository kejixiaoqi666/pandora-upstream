package service

import (
	"context"
	"testing"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// 按网段拉黑不封自家机器的精确地址（xiaobai 12-19 定，PR #281 重做）：自家精确地址只认精确写到它的拦截，
// 同网段的其他地址照拦；裸 IP 与等价的 /32、/128 是同一条精确规则；自动封禁、令牌规则不受影响。
func TestIPDenyRangeSkipsOnlyExactOwnAddrs(t *testing.T) {
	ctx := context.Background()
	newSvc := func(rules ...model.Rule) *Service {
		s := newTestService(ModeEnforce, 0, nil, rules...)
		snap := s.snap.Load()
		// 宽的自家集合（网段标记、节点 IPv6 /64）只影响评分与限流；豁免网段拉黑只看 ownExact
		snap.ownIPs.add("198.51.0.0/16")
		snap.ownIPs.add("2001:db8:1::/64")
		snap.ownIPs.seal()
		snap.ownExact.add("198.51.100.7")
		snap.ownExact.add("2001:db8:1::7")
		snap.ownExact.seal()
		return s
	}
	check := func(s *Service, ip, tok string) string {
		return s.Check(ctx, ScopeSubscription, ip, "clash.meta/1.18", tok)
	}

	ranges := newSvc(rule(KindIP, ActionDeny, ScopeAll, "198.51.100.0/24"), rule(KindIP, ActionDeny, ScopeAll, "2001:db8:1::/48"))
	for ip, want := range map[string]string{
		"198.51.100.7":        DecisionPass,  // 自家精确地址
		"::ffff:198.51.100.7": DecisionPass,  // 同一地址的 4in6 写法
		"2001:db8:1::7":       DecisionPass,  // 自家 IPv6 精确地址
		"198.51.100.8":        DecisionBlock, // 同网段的别人
		"198.51.1.1":          DecisionPass,  // 宽标记里但不在拉黑网段：本来就不拦
		"2001:db8:1::8":       DecisionBlock, // 自家 /64 里的别的地址照拦
	} {
		if got := check(ranges, ip, "tok-own-aaaaaaaa"); got != want {
			t.Fatalf("网段拉黑 %s：应 %s，得 %s", ip, want, got)
		}
		if got := ranges.Check(ctx, ScopeSite, ip, "Mozilla/5.0", ""); got != want {
			t.Fatalf("网站范围 %s：应 %s，得 %s", ip, want, got)
		}
	}
	// 宽标记的网段（/16）里的外人不因为标记跳过拉黑
	wide := newSvc(rule(KindIP, ActionDeny, ScopeAll, "198.51.200.0/24"))
	if got := check(wide, "198.51.200.9", ""); got != DecisionBlock {
		t.Fatalf("宽标记里的外人照拦：得 %s", got)
	}

	// 精确拦截：裸 IP 与 /32、/128 结果一致，对自家地址和别人都生效（与网段拉黑并存也一样）
	for _, c := range []struct{ rule, own, other string }{
		{"198.51.100.7", "198.51.100.7", "198.51.100.9"},
		{"198.51.100.7/32", "198.51.100.7", "198.51.100.9"},
		{"2001:db8:1::7", "2001:db8:1::7", "2001:db8:1::9"},
		{"2001:db8:1::7/128", "2001:db8:1::7", "2001:db8:1::9"},
	} {
		s := newSvc(rule(KindIP, ActionDeny, ScopeAll, c.rule), rule(KindIP, ActionDeny, ScopeAll, "198.51.100.0/24"))
		if got := check(s, c.own, ""); got != DecisionBlock {
			t.Fatalf("精确拦截 %s 对自家地址 %s 应生效：得 %s", c.rule, c.own, got)
		}
		only := newSvc(rule(KindIP, ActionDeny, ScopeAll, c.rule))
		if got := check(only, c.own, ""); got != DecisionBlock {
			t.Fatalf("单独的精确拦截 %s 对自家地址 %s 应生效：得 %s", c.rule, c.own, got)
		}
		if got := check(only, c.other, ""); got != DecisionPass {
			t.Fatalf("精确拦截 %s 不该拦到 %s：得 %s", c.rule, c.other, got)
		}
	}

	// ::ffff:a.b.c.d/128 以前从不命中，照旧不命中：这样写的放行规则不能突然放过令牌拦截
	mapped := newTestService(ModeEnforce, 0, nil, rule(KindIP, ActionAllow, ScopeAll, "::ffff:198.51.100.7/128"), rule(KindToken, ActionDeny, ScopeAll, "tok-bad-bbbbbbbb"))
	if got := check(mapped, "198.51.100.7", "tok-bad-bbbbbbbb"); got != DecisionBlock {
		t.Fatalf("映射地址的 /128 放行不该生效：得 %s", got)
	}

	// 自动封禁（含网段）与令牌拦截照旧拦自家精确地址
	auto := newSvc(model.Rule{Kind: KindIP, Action: ActionDeny, Scope: ScopeAll, Value: "198.51.100.0/24", Source: RuleSourceAuto})
	if got := check(auto, "198.51.100.7", ""); got != DecisionBlock {
		t.Fatalf("自动封禁不受影响：得 %s", got)
	}
	tok := newSvc(rule(KindToken, ActionDeny, ScopeAll, "tok-bad-bbbbbbbb"))
	if got := check(tok, "198.51.100.7", "tok-bad-bbbbbbbb"); got != DecisionBlock {
		t.Fatalf("令牌拦截不受影响：得 %s", got)
	}
}
