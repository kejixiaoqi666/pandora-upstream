package service

import (
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

var t0 = time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC)

func res(country string, asn uint32) ipintel.Class {
	return ipintel.Class{Kind: ipintel.KindISP, Confidence: ipintel.ConfHigh, Country: country, ASN: asn}
}

func dc() ipintel.Class {
	return ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfHigh, Country: "US", ASN: 16509}
}

func pull(at time.Time, ip string, c ipintel.Class) obs {
	return obs{at: at, ip: ip, ua: "clash.meta/1.18", family: "clash", ok: true, class: c}
}

func hasRule(hits []Hit, code string) bool {
	for _, h := range hits {
		if h.Code == code {
			return true
		}
	}
	return false
}

func TestSharedTokenNeedsManyIPsAndManyNetworks(t *testing.T) {
	var many []obs
	for i := 0; i < 9; i++ {
		many = append(many, pull(t0.Add(time.Duration(i)*time.Hour), "198.51.100."+string(rune('1'+i)), res("CN", uint32(100+i%5))))
	}
	if !hasRule(evalAccount(acctInput{obs: many}, nil, t0.Add(24*time.Hour)), RuleSharedToken) {
		t.Fatal("9 个 IP、5 个 AS 应命中共享订阅")
	}
	// 同样 9 个 IP 都在一个 AS 里（一个家庭宽带 / 一个办公室）不算
	for i := range many {
		many[i].class = res("CN", 100)
	}
	if hasRule(evalAccount(acctInput{obs: many}, nil, t0.Add(24*time.Hour)), RuleSharedToken) {
		t.Fatal("同一个 AS 里的多个 IP 不该命中共享订阅")
	}
}

func TestCrossCountryIgnoresDatacenterAndSlowHops(t *testing.T) {
	mk := func(gap time.Duration, second ipintel.Class, rounds int) []obs {
		var out []obs
		at := t0
		for i := 0; i < rounds; i++ {
			out = append(out, pull(at, "203.0.113.1", res("CN", 1)), pull(at.Add(gap), "203.0.113.2", second))
			at = at.Add(2 * time.Hour)
		}
		return out
	}
	if !hasRule(evalAccount(acctInput{obs: mk(5*time.Minute, res("JP", 2), 3)}, nil, t0), RuleCrossCountry) {
		t.Fatal("十分钟内中日两国并发三次应命中")
	}
	if hasRule(evalAccount(acctInput{obs: mk(5*time.Minute, dc(), 3)}, nil, t0), RuleCrossCountry) {
		t.Fatal("一边是机房（可能是代理）不该算跨国并发")
	}
	if hasRule(evalAccount(acctInput{obs: mk(30*time.Minute, res("JP", 2), 3)}, nil, t0), RuleCrossCountry) {
		t.Fatal("间隔超过十分钟不该算并发")
	}
	if hasRule(evalAccount(acctInput{obs: mk(5*time.Minute, res("JP", 2), 1)}, nil, t0), RuleCrossCountry) {
		t.Fatal("只出现一次不够")
	}
}

func TestFixedIntervalNeedsEnoughPullsAndTightGaps(t *testing.T) {
	var even, jitter []obs
	for i := 0; i < 14; i++ {
		even = append(even, pull(t0.Add(time.Duration(i)*time.Hour), "203.0.113.1", res("CN", 1)))
		jitter = append(jitter, pull(t0.Add(time.Duration(i)*time.Hour+time.Duration(i*i%7)*7*time.Minute), "203.0.113.1", res("CN", 1)))
	}
	if !hasRule(evalAccount(acctInput{obs: even}, nil, t0), RuleFixedInterval) {
		t.Fatal("每小时整点拉取应命中固定间隔")
	}
	if hasRule(evalAccount(acctInput{obs: jitter}, nil, t0), RuleFixedInterval) {
		t.Fatal("间隔有明显波动不该命中")
	}
	if hasRule(evalAccount(acctInput{obs: even[:8]}, nil, t0), RuleFixedInterval) {
		t.Fatal("拉取太少不该命中")
	}
}

func TestPullWithoutUseNeedsActiveOldSubscriptionAndZeroTraffic(t *testing.T) {
	var pulls []obs
	for i := 0; i < 25; i++ {
		pulls = append(pulls, pull(t0.Add(time.Duration(i)*7*time.Minute), "203.0.113.1", res("CN", 1)))
	}
	now := t0.Add(7 * 24 * time.Hour)
	base := acctInput{obs: pulls, hasFt: true, fact: AccountFact{Created: t0.Add(-5 * 24 * time.Hour), Active: true}}
	if !hasRule(evalAccount(base, nil, now), RulePullWithoutUse) {
		t.Fatal("有效订阅、开通 5 天、拉了 25 次、零流量应命中")
	}
	used := base
	used.fact.UsedBytes = 1
	if hasRule(evalAccount(used, nil, now), RulePullWithoutUse) {
		t.Fatal("用过流量不该命中")
	}
	fresh := base
	fresh.fact.Created = now.Add(-time.Hour)
	if hasRule(evalAccount(fresh, nil, now), RulePullWithoutUse) {
		t.Fatal("刚开通的订阅还没来得及用，不该命中")
	}
	expired := base
	expired.fact.Active = false
	if hasRule(evalAccount(expired, nil, now), RulePullWithoutUse) {
		t.Fatal("订阅已失效不该命中")
	}
}

func TestSharedIPIgnoresDatacenterSources(t *testing.T) {
	shared := map[string]int{"203.0.113.9": 5}
	home := []obs{pull(t0, "203.0.113.9", res("CN", 1))}
	if !hasRule(evalAccount(acctInput{obs: home}, shared, t0), RuleSharedIP) {
		t.Fatal("住宅 IP 同时被另外 4 个账号用应命中")
	}
	if hasRule(evalAccount(acctInput{obs: []obs{pull(t0, "203.0.113.9", dc())}}, shared, t0), RuleSharedIP) {
		t.Fatal("机房出口本来就共享，不该算")
	}
}

func TestBrowserUAFromDatacenterNeedsBrowserAndDatacenter(t *testing.T) {
	const chrome = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/101.0.4951.67 Safari/537.36"
	mk := func(ua string, c ipintel.Class, n int) []obs {
		var out []obs
		for i := 0; i < n; i++ {
			o := pull(t0.Add(time.Duration(i)*time.Hour), "203.0.113.7", c)
			o.ua, o.family = ua, "other"
			out = append(out, o)
		}
		return out
	}
	if !hasRule(evalAccount(acctInput{obs: mk(chrome, dc(), 3)}, nil, t0), RuleBrowserDC) {
		t.Fatal("浏览器标识从机房拉 3 次应命中")
	}
	if hasRule(evalAccount(acctInput{obs: mk(chrome, dc(), 2)}, nil, t0), RuleBrowserDC) {
		t.Fatal("只有 2 次不够")
	}
	if hasRule(evalAccount(acctInput{obs: mk(chrome, res("CN", 4134), 5)}, nil, t0), RuleBrowserDC) {
		t.Fatal("浏览器标识从住宅或移动网络拉不该命中（用户点开订阅链接）")
	}
	mid := ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: ipintel.ConfMedium, Country: "US", ASN: 16509}
	if hasRule(evalAccount(acctInput{obs: mk(chrome, mid, 5)}, nil, t0), RuleBrowserDC) {
		t.Fatal("来源把握不高不该命中")
	}
	if hasRule(evalAccount(acctInput{obs: mk("clash.meta/1.18 Mozilla/5.0", dc(), 5)}, nil, t0), RuleBrowserDC) {
		t.Fatal("订阅客户端（含 Mozilla 字样）从机房拉不算浏览器")
	}
	if hasRule(evalAccount(acctInput{obs: mk("curl/8.14.1", dc(), 5)}, nil, t0), RuleBrowserDC) {
		t.Fatal("脚本库标识归「客户端标识异常」，不重复算")
	}
}

func TestFailuresAreNotPulls(t *testing.T) {
	o := pull(t0, "203.0.113.1", res("CN", 1))
	o.ok = false
	if got := evalAccount(acctInput{obs: []obs{o, o, o}}, nil, t0); len(got) != 0 {
		t.Fatalf("只有失败不该命中任何规则：%v", got)
	}
}

func TestJudgeNeedsScoreRulesAndStrongEvidenceForBan(t *testing.T) {
	cases := []struct {
		name string
		hits []Hit
		want string
	}{
		{"一条规则分再高也不进判定", []Hit{{Code: RuleCrossCountry, Score: 40}}, ""},
		{"两条但分不够", []Hit{{Code: RuleFixedInterval, Score: 5}, {Code: RuleSharedIP, Score: 10}}, ""},
		{"两条弱规则分够了是观察", []Hit{{Code: RuleHighRateAnomaly, Score: 25}, {Code: RuleMultiNetwork, Score: 20}, {Code: RuleUAAnomaly, Score: 15}}, VerdictWatch},
		{"有强证据但分不到拉黑线是观察", []Hit{{Code: RuleSharedToken, Score: 35}, {Code: RuleMultiClient, Score: 15}}, VerdictWatch},
		{"强证据加分够了是本应拉黑", []Hit{{Code: RuleSharedToken, Score: 35}, {Code: RuleCrossCountry, Score: 40}, {Code: RuleMultiClient, Score: 15}}, VerdictWouldBan},
		{"分很高但没有强证据不会拉黑", []Hit{{Code: RuleHighRateAnomaly, Score: 25}, {Code: RuleMultiNetwork, Score: 20}, {Code: RuleUAAnomaly, Score: 15}, {Code: RuleMultiClient, Score: 15}, {Code: RuleDatacenterSource, Score: 15}, {Code: RulePullWithoutUse, Score: 20}}, VerdictWatch},
	}
	for _, c := range cases {
		if got := judge(c.hits).Verdict; got != c.want {
			t.Errorf("%s：应为 %q，得到 %q", c.name, c.want, got)
		}
	}
}

func TestRuleWeightsMatchCatalog(t *testing.T) {
	// 作业里每条命中的分数取自目录，目录里每条规则编号唯一
	seen := map[string]bool{}
	for _, d := range RuleDefs {
		if seen[d.Code] {
			t.Fatalf("规则编号重复：%s", d.Code)
		}
		seen[d.Code] = true
		if d.Weight <= 0 || d.Name == "" || d.Desc == "" || d.Threshold == "" {
			t.Fatalf("规则 %s 目录信息不全", d.Code)
		}
	}
}
