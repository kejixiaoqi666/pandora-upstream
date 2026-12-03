package service

import (
	"context"
	"errors"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"net/netip"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

func rule(kind, action, scope, value string) model.Rule {
	v, ok := NormalizeRuleValue(kind, value)
	if !ok {
		panic("bad rule " + value)
	}
	return model.Rule{Kind: kind, Action: action, Scope: scope, Value: v}
}

func newTestService(mode string, subIPPerMin int, lim Limiter, rules ...model.Rule) *Service {
	s := New(nil, nil, lim)
	s.snap.Store(buildSnapshot(model.Settings{Mode: mode, SubIPPerMinute: subIPPerMin}, rules))
	s.now = func() time.Time { return time.Date(2026, 11, 3, 10, 30, 0, 0, time.UTC) }
	return s
}

func TestNormalizeRuleValue(t *testing.T) {
	cases := []struct {
		kind, in, want string
		ok             bool
	}{
		{KindIP, " 1.2.3.4 ", "1.2.3.4", true},
		{KindIP, "10.1.2.3/8", "10.0.0.0/8", true},
		{KindIP, "::ffff:1.2.3.4", "1.2.3.4", true},
		{KindIP, "not-an-ip", "", false},
		{KindUA, " Python-Requests ", "python-requests", true},
		{KindUA, "x", "", false},
		{KindToken, "abcdefgh-token", TokenHash("abcdefgh-token"), true},
		{KindToken, TokenHash("t"), TokenHash("t"), true},
		{KindToken, "short", "", false},
		{"bogus", "x", "", false},
	}
	for _, c := range cases {
		got, ok := NormalizeRuleValue(c.kind, c.in)
		if ok != c.ok || got != c.want {
			t.Fatalf("%s %q：应为 (%q, %v)，得到 (%q, %v)", c.kind, c.in, c.want, c.ok, got, ok)
		}
	}
}

func TestIPSetMatchesAddressesAndNetworks(t *testing.T) {
	s := newIPSet()
	s.add("203.0.113.7")
	s.add("198.51.100.0/24")
	s.add("2001:db8::/32")
	s.seal()
	for ip, want := range map[string]bool{
		"203.0.113.7": true, "203.0.113.8": false, "198.51.100.99": true, "198.51.101.1": false,
		"2001:db8:abcd::1": true, "2001:dead::1": false, "::ffff:203.0.113.7": true,
	} {
		a, _ := parseAddr(ip)
		if got := s.has(a); got != want {
			t.Fatalf("%s：应为 %v", ip, want)
		}
	}
}

func TestCheckPriorityAndModes(t *testing.T) {
	ctx := context.Background()
	rules := []model.Rule{
		rule(KindIP, ActionDeny, ScopeAll, "203.0.113.0/24"),
		rule(KindIP, ActionAllow, ScopeAll, "203.0.113.9"),
		rule(KindUA, ActionDeny, ScopeSubscription, "python-requests"),
		rule(KindToken, ActionDeny, ScopeSubscription, "leaked-token-value"),
		rule(KindToken, ActionAllow, ScopeSubscription, "vip-token-value"),
		rule(KindIP, ActionDeny, ScopeSite, "192.0.2.1"),
	}
	enforce := newTestService(ModeEnforce, 0, nil, rules...)
	monitor := newTestService(ModeMonitor, 0, nil, rules...)

	type tc struct {
		name, scope, ip, ua, token string
		blocked                    bool
		reason                     string
	}
	cases := []tc{
		{"网段内被拦", ScopeSubscription, "203.0.113.5", "clash", "tok-a-aaaaaaaa", true, ReasonIPDeny},
		{"IP 白名单压过网段黑名单", ScopeSubscription, "203.0.113.9", "clash", "tok-a-aaaaaaaa", false, ""},
		{"UA 命中（不分大小写）", ScopeSubscription, "1.1.1.1", "Python-Requests/2.31", "tok-a-aaaaaaaa", true, ReasonUADeny},
		{"令牌黑名单", ScopeSubscription, "1.1.1.1", "clash", "leaked-token-value", true, ReasonTokenDeny},
		{"令牌白名单压过 UA 黑名单", ScopeSubscription, "1.1.1.1", "python-requests", "vip-token-value", false, ""},
		{"UA 规则只管订阅", ScopeSite, "1.1.1.1", "python-requests", "", false, ""},
		{"范围只在网站的 IP 规则", ScopeSite, "192.0.2.1", "x", "", true, ReasonIPDeny},
		{"订阅里不受网站 IP 规则影响", ScopeSubscription, "192.0.2.1", "clash", "tok-a-aaaaaaaa", false, ""},
		{"正常请求放行", ScopeSubscription, "8.8.8.8", "clash.meta", "tok-a-aaaaaaaa", false, ""},
	}
	for _, c := range cases {
		if got := enforce.blockedCheck(ctx, c.scope, c.ip, c.ua, c.token); got != c.blocked {
			t.Fatalf("拦截模式 %s：应为 %v", c.name, c.blocked)
		}
		// 监控模式从不拦
		if monitor.blockedCheck(ctx, c.scope, c.ip, c.ua, c.token) {
			t.Fatalf("监控模式 %s：不该拦", c.name)
		}
	}
	// 监控模式下命中的算「本应拦」，拦截模式算「已拦」
	enforce.mu.Lock()
	monitor.mu.Lock()
	defer enforce.mu.Unlock()
	defer monitor.mu.Unlock()
	var wouldBlock, blocked int64
	for k, n := range monitor.counters {
		if k.verdict == VerdictWouldBlock {
			wouldBlock += n
		}
	}
	for k, n := range enforce.counters {
		if k.verdict == VerdictBlocked {
			blocked += n
		}
	}
	if wouldBlock != 4 || blocked != 4 {
		t.Fatalf("监控本应拦 %d、拦截已拦 %d，各应为 4", wouldBlock, blocked)
	}
	if len(enforce.events) != 4 {
		t.Fatalf("拦截事件应有 4 条，得到 %d", len(enforce.events))
	}
	ev := <-enforce.events
	if ev.TokenHash == "" || len(ev.TokenHash) != 64 {
		t.Fatal("事件带令牌哈希、不带令牌明文")
	}
}

type fakeLimiter struct{ deny bool }

func (f fakeLimiter) Allow(context.Context, ratelimit.Rule, string) error {
	if f.deny {
		return errors.New("limited")
	}
	return nil
}

func TestCheckRateByIP(t *testing.T) {
	ctx := context.Background()
	if newTestService(ModeEnforce, 0, fakeLimiter{deny: true}).blockedCheck(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") {
		t.Fatal("上限为 0 表示不额外限流")
	}
	if !newTestService(ModeEnforce, 30, fakeLimiter{deny: true}).blockedCheck(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") {
		t.Fatal("超限的来源 IP 应被拦")
	}
	if newTestService(ModeEnforce, 30, fakeLimiter{}).blockedCheck(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") {
		t.Fatal("没超限不该拦")
	}
	if newTestService(ModeEnforce, 30, fakeLimiter{deny: true}).blockedCheck(ctx, ScopeSite, "1.1.1.1", "clash", "") {
		t.Fatal("额外限流只管订阅")
	}
}

func parseAddr(s string) (netip.Addr, error) { return netip.ParseAddr(s) }

type fakeClass struct{ cl ipintel.Class }

func (f fakeClass) ClassifySource(context.Context, netip.Addr) ipintel.Class { return f.cl }

func TestCheckByNetworkClass(t *testing.T) {
	ctx := context.Background()
	mk := func(mode string, dc, scan bool, cl ipintel.Class) *Service {
		s := New(nil, nil, nil)
		s.snap.Store(buildSnapshot(model.Settings{Mode: mode, BlockDatacenter: dc, BlockScanner: scan}, nil))
		s.UseIPClass(fakeClass{cl})
		return s
	}
	dc := ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, ASName: "EXAMPLE-CLOUD"}
	if !mk(ModeEnforce, true, false, dc).blockedCheck(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") {
		t.Fatal("开着机房开关、高把握的机房来源应被拦")
	}
	if mk(ModeEnforce, false, true, dc).blockedCheck(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") {
		t.Fatal("机房开关关着不该拦")
	}
	if mk(ModeEnforce, true, false, ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfMedium}).blockedCheck(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") {
		t.Fatal("中把握的分类不动")
	}
	if mk(ModeEnforce, true, true, ipintel.Class{Kind: ipintel.KindISP, Confidence: ipintel.ConfHigh}).blockedCheck(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") {
		t.Fatal("住宅宽带不该拦")
	}
	if !mk(ModeEnforce, false, true, ipintel.Class{Kind: ipintel.KindScanner, Confidence: ipintel.ConfHigh}).blockedCheck(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") {
		t.Fatal("开着扫描器开关应拦扫描器")
	}
	if mk(ModeEnforce, true, true, dc).blockedCheck(ctx, ScopeSite, "1.1.1.1", "clash", "") {
		t.Fatal("按来源网络只管订阅")
	}
	mon := mk(ModeMonitor, true, false, dc)
	if mon.blockedCheck(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") {
		t.Fatal("监控模式只记录")
	}
	ev := <-mon.events
	if ev.Reason != ReasonDatacenterIP || ev.Verdict != VerdictWouldBlock || ev.Detail != "EXAMPLE-CLOUD" {
		t.Fatalf("事件应记机房来源与 AS 名，得到 %+v", ev)
	}
	// 白名单压过按来源网络
	allow := New(nil, nil, nil)
	allow.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, BlockDatacenter: true}, []model.Rule{rule(KindIP, ActionAllow, ScopeAll, "1.1.1.1")}))
	allow.UseIPClass(fakeClass{dc})
	if allow.blockedCheck(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") {
		t.Fatal("IP 白名单应压过机房判定")
	}
}

// blockedCheck 把判定结果折成「是否被拦」，旧用例沿用。
func (s *Service) blockedCheck(ctx context.Context, scope, ip, ua, token string) bool {
	return s.Check(ctx, scope, ip, ua, token) == DecisionBlock
}

func TestDistinctIPsMemoSkipsRedisForRepeatSource(t *testing.T) {
	mr := miniredis.RunT(t)
	s := newTestService(ModeMonitor, 0, nil)
	s.UseRedis(redis.NewClient(&redis.Options{Addr: mr.Addr()}))
	ctx := context.Background()
	hash := TokenHash("a-subscription-token")
	if n := s.distinctIPs(ctx, hash, "198.51.100.1"); n != 1 {
		t.Fatalf("第一个来源应为 1，得到 %d", n)
	}
	mr.FlushAll() // 之后同一来源再来，必须直接用本地缓存，不再碰 Redis
	if n := s.distinctIPs(ctx, hash, "198.51.100.1"); n != 1 || len(mr.Keys()) != 0 {
		t.Fatalf("重复来源不该再问 Redis：n=%d keys=%v", n, mr.Keys())
	}
	if n := s.distinctIPs(ctx, hash, "198.51.100.2"); n != 1 || len(mr.Keys()) == 0 {
		t.Fatalf("新来源必须问 Redis：n=%d", n)
	}
}

func TestRejectIPv6CountsWithoutHit(t *testing.T) {
	s := newTestService(ModeEnforce, 0, nil)
	s.RejectIPv6(context.Background(), "2001:db8::1", "ua", true)
	s.RejectIPv6(context.Background(), "2001:db8::1", "ua", false)
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for k, v := range s.counters {
		if k.reason == ReasonIPv6Rejected && k.scope == ScopeSite && k.verdict == VerdictBlocked {
			n += v
		}
	}
	if n != 2 || len(s.hits) != 0 || len(s.events) != 1 {
		t.Fatalf("计数 %d、告警命中 %v、事件 %d", n, s.hits, len(s.events))
	}
}

func TestSourceNet(t *testing.T) {
	cases := map[string]string{
		"203.0.113.9":                      "203.0.113.9",
		"2001:db8:1:2:aaaa:bbbb:cccc:dddd": "2001:db8:1:2::/64",
		"2001:db8:1:2::1":                  "2001:db8:1:2::/64",
		"::ffff:203.0.113.9":               "::ffff:203.0.113.9",
		"bad":                              "bad",
	}
	for in, want := range cases {
		if got := sourceNet(in); got != want {
			t.Errorf("%s: got %s want %s", in, got, want)
		}
	}
}

func TestCheckKeepsRequestIDAcrossDecisions(t *testing.T) {
	const id = "018f1234-5678-7abc-8def-0123456789ad"
	ctx := reqmeta.With(t.Context(), reqmeta.Meta{RequestID: id})
	for _, tc := range []struct{ mode, decision, verdict string }{
		{ModeMonitor, DecisionPass, VerdictWouldBlock},
		{ModeEnforce, DecisionBlock, VerdictBlocked},
		{ModeEnforce, DecisionChallenge, VerdictChallenged},
	} {
		s, _ := challengeService(t, true, &fakeChallenger{ok: true})
		s.snap.Store(buildSnapshot(model.Settings{Mode: tc.mode, SiteIPPerMinute: 1, SiteChallenge: tc.decision == DecisionChallenge}, nil))
		if got := s.Check(ctx, ScopeSite, "198.51.100.7", "example", ""); got != tc.decision || len(s.events) != 1 {
			t.Fatalf("期望处置 %s 和一条样本，得到 %s、%d 条", tc.decision, got, len(s.events))
		}
		ev := <-s.events
		if ev.Verdict != tc.verdict || ev.RequestID == nil || *ev.RequestID != id {
			t.Fatalf("处置样本未保留本次请求：%+v", ev)
		}
	}
}

func TestEventsDedupWithinMinute(t *testing.T) {
	s := newTestService(ModeEnforce, 0, nil)
	firstID := "018f1234-5678-7abc-8def-0123456789ab"
	for i := 0; i < 5; i++ {
		id := firstID
		if i > 0 {
			id = "018f1234-5678-7abc-8def-0123456789ac"
		}
		ctx := reqmeta.With(context.Background(), reqmeta.Meta{RequestID: id})
		s.RejectIPv6(ctx, "2001:db8::9", "ua", true)
	}
	if len(s.events) != 1 {
		t.Fatalf("一分钟内重复只落 1 条事件，得 %d", len(s.events))
	}
	if ev := <-s.events; ev.RequestID == nil || *ev.RequestID != firstID {
		t.Fatalf("重复事件应保留第一条 request_id，得 %+v", ev.RequestID)
	}
	n := int64(0)
	s.mu.Lock()
	for k, v := range s.counters {
		if k.reason == ReasonIPv6Rejected {
			n += v
		}
	}
	s.mu.Unlock()
	if n != 5 {
		t.Fatalf("计数不能丢，得 %d", n)
	}
	s.RejectIPv6(context.Background(), "2001:db8::a", "ua", true)
	if len(s.events) != 1 {
		t.Fatalf("读取首条后，不同来源仍应再记一条，得 %d", len(s.events))
	}
}
