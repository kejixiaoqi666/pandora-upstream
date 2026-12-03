package service

import (
	"context"
	"slices"
	"testing"

	"github.com/aegispanel/aegis/internal/module/security/model"
	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

func TestUAPoints(t *testing.T) {
	cases := []struct {
		ua     string
		points int
		name   string
	}{
		{"", pointsUAEmpty, "ua_empty"},
		{"clash.meta/1.18.0", 0, ""},
		{"Shadowrocket/2.2.50 CFNetwork/1485 Darwin/23.1.0", 0, ""},
		{"v2rayNG/1.8.5", 0, ""},
		{"curl/8.4.0", pointsUAScript, "ua_script"},
		{"python-requests/2.31", pointsUAScript, "ua_script"},
		{"Go-http-client/1.1", pointsUAScript, "ua_script"},
		{"Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 Chrome/120", pointsUABrowser, "ua_browser"},
		{"SomethingOdd/1", pointsUAUnknown, "ua_unknown"},
	}
	for _, c := range cases {
		p, n := uaPoints(c.ua)
		if p != c.points || n != c.name {
			t.Fatalf("%q：应为 (%d, %q)，得到 (%d, %q)", c.ua, c.points, c.name, p, n)
		}
	}
}

func TestScoreAddsSignals(t *testing.T) {
	dc := ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh}
	total, why := score(scoreInput{ua: "curl/8", class: dc, distinctIPs: 9})
	if total != pointsUAScript+pointsDatacentr+pointsManyIPs {
		t.Fatalf("三条线索应叠加，得到 %d", total)
	}
	if !slices.Equal(why, []string{"ua_script", "datacenter", "ips_9"}) {
		t.Fatalf("线索简称不对：%v", why)
	}
	if total, _ := score(scoreInput{ua: "clash.meta", class: ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfMedium}}); total != 0 {
		t.Fatalf("已知客户端、中把握的机房分类不加分，得到 %d", total)
	}
	if total, _ := score(scoreInput{ua: "clash", distinctIPs: manyIPsThreshold - 1}); total != 0 {
		t.Fatal("没到阈值的不同 IP 数不加分")
	}
}

func TestScoreVerdict(t *testing.T) {
	cases := []struct {
		total, obs, hp, blk int
		reason, kind        string
	}{
		{10, 30, 60, 90, "", ""},
		{30, 30, 60, 90, ReasonScoreObserve, kindObserve},
		{65, 30, 60, 90, ReasonScoreHoneypot, kindHoneypot},
		{95, 30, 60, 90, ReasonScoreBlock, kindBlock},
		{95, 0, 0, 0, "", ""},
		{95, 0, 60, 0, ReasonScoreHoneypot, kindHoneypot},
		{50, 0, 60, 0, "", ""},
	}
	for _, c := range cases {
		reason, kind := scoreVerdict(c.total, c.obs, c.hp, c.blk)
		if reason != c.reason || kind != c.kind {
			t.Fatalf("%+v：得到 (%q, %q)", c, reason, kind)
		}
	}
}

func TestScoreOrderProblem(t *testing.T) {
	if scoreOrderProblem(30, 60, 90) != "" || scoreOrderProblem(0, 60, 0) != "" || scoreOrderProblem(0, 0, 0) != "" {
		t.Fatal("从低到高或没启用的不该报错")
	}
	if scoreOrderProblem(70, 60, 0) == "" || scoreOrderProblem(0, 80, 60) == "" || scoreOrderProblem(90, 0, 60) == "" {
		t.Fatal("线倒挂应报错")
	}
}

func TestCheckScoringDecisions(t *testing.T) {
	ctx := context.Background()
	mk := func(mode string) *Service {
		s := New(nil, nil, nil)
		s.snap.Store(buildSnapshot(model.Settings{Mode: mode, ScoreObserve: 30, ScoreHoneypot: 60, ScoreBlock: 90}, nil))
		s.UseIPClass(fakeClass{ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, ASName: "EXAMPLE-CLOUD"}})
		return s
	}
	enforce := mk(ModeEnforce)
	// 脚本 UA 50 + 机房 40 = 90 → 拦截
	if got := enforce.Check(ctx, ScopeSubscription, "1.1.1.1", "curl/8", "tok-a-aaaaaaaa"); got != DecisionBlock {
		t.Fatalf("90 分应拦截，得到 %s", got)
	}
	// 浏览器 25 + 机房 40 = 65 → 蜜罐
	if got := enforce.Check(ctx, ScopeSubscription, "1.1.1.1", "Mozilla/5.0 Chrome", "tok-a-aaaaaaaa"); got != DecisionHoneypot {
		t.Fatalf("65 分应给假订阅，得到 %s", got)
	}
	// 已知客户端 0 + 机房 40 = 40 → 观察，放行
	if got := enforce.Check(ctx, ScopeSubscription, "1.1.1.1", "clash.meta", "tok-a-aaaaaaaa"); got != DecisionPass {
		t.Fatalf("40 分只观察，得到 %s", got)
	}
	// 评分只管订阅
	if got := enforce.Check(ctx, ScopeSite, "1.1.1.1", "curl/8", ""); got != DecisionPass {
		t.Fatalf("评分不管网站入口，得到 %s", got)
	}
	// 监控模式从不处置，只记
	mon := mk(ModeMonitor)
	if got := mon.Check(ctx, ScopeSubscription, "1.1.1.1", "curl/8", "tok-a-aaaaaaaa"); got != DecisionPass {
		t.Fatalf("监控模式不处置，得到 %s", got)
	}
	ev := <-mon.events
	if ev.Verdict != VerdictWouldBlock || ev.Reason != ReasonScoreBlock || ev.Detail != "90 分：ua_script、datacenter" {
		t.Fatalf("事件不对：%+v", ev)
	}
	// IP 白名单压过评分
	allow := New(nil, nil, nil)
	allow.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, ScoreBlock: 50}, []model.Rule{rule(KindIP, ActionAllow, ScopeAll, "1.1.1.1")}))
	if got := allow.Check(ctx, ScopeSubscription, "1.1.1.1", "curl/8", "tok-a-aaaaaaaa"); got != DecisionPass {
		t.Fatalf("白名单应压过评分，得到 %s", got)
	}
}

func TestCheckSiteScopePolicies(t *testing.T) {
	ctx := context.Background()
	s := New(nil, nil, nil)
	s.snap.Store(buildSnapshot(model.Settings{Mode: ModeEnforce, SiteBlockDatacenter: true}, nil))
	s.UseIPClass(fakeClass{ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh}})
	if s.Check(ctx, ScopeSite, "1.1.1.1", "x", "") != DecisionBlock {
		t.Fatal("网站入口开着机房开关应拦")
	}
	if s.Check(ctx, ScopeSubscription, "1.1.1.1", "clash", "tok-a-aaaaaaaa") != DecisionPass {
		t.Fatal("订阅的开关是另一个，没开就放行")
	}
}
