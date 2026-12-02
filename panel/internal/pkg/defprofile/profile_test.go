package defprofile

import (
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/ipintel"
)

var t0 = time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC)

// hr 造一个小时汇总：第 h 小时（相对 t0）、服务器 srv、场景 sc、次数 n。
func hr(h int, srv string, sc int, n int64) Hour {
	return Hour{Start: t0.Add(time.Duration(h) * time.Hour), Server: srv, Scenario: sc, Count: n}
}

func codes(r Result) map[string]int {
	m := map[string]int{}
	for _, e := range r.Evidence {
		m[e.Code] = e.Points
	}
	return m
}

func TestExtractFeatures(t *testing.T) {
	hours := []Hour{
		hr(5, "a", 1, 10), hr(5, "b", 2, 5), // 同一小时两台服务器两个场景
		hr(6, "a", 1, 100),
		hr(7, "a", 9, 1),
		hr(30, "a", 1, 7), // 隔了一段，第二天
		{Start: t0.Add(31 * time.Hour), Server: "a", Scenario: 1, Count: 3, MaxLevel: 3, Authenticated: true},
		hr(40, "a", 1, 0), // 次数为 0 且没认证：不算活动
	}
	f := Extract(hours)
	if f.ActiveHours != 5 || f.Streak != 3 || f.ActiveDays != 2 || f.Servers != 2 || f.PeakPerHour != 100 || f.TotalEvents != 126 {
		t.Fatalf("特征 %+v", f)
	}
	if f.MaxLevel != 3 || f.AuthHours != 1 || len(f.Scenarios) != 3 || f.Scenarios[0] != 1 || f.Scenarios[2] != 9 {
		t.Fatalf("特征 %+v", f)
	}
	if f.MeanPerHour != 25.2 {
		t.Fatalf("平均 %v", f.MeanPerHour)
	}
	if got := Extract(nil); got.ActiveHours != 0 || got.Streak != 0 || got.Scenarios != nil {
		t.Fatalf("空输入 %+v", got)
	}
}

func TestStreakBreaksOnGap(t *testing.T) {
	f := Extract([]Hour{hr(0, "a", 1, 1), hr(1, "a", 1, 1), hr(3, "a", 1, 1), hr(4, "a", 1, 1), hr(5, "a", 1, 1)})
	if f.Streak != 3 {
		t.Fatalf("连续段应是 3，得 %d", f.Streak)
	}
	// 同一小时多行不重复计数
	f = Extract([]Hour{hr(0, "a", 1, 1), hr(0, "b", 2, 1), hr(1, "a", 1, 1)})
	if f.Streak != 2 || f.ActiveHours != 2 {
		t.Fatalf("%+v", f)
	}
}

func dc(domestic bool, conf ipintel.Confidence) ipintel.Class {
	return ipintel.Class{Kind: ipintel.KindDatacenter, Confidence: conf, Domestic: domestic}
}

// 真实扫描的行为轨迹：给定输入，断言评分档与关键证据，并且分数恰好等于证据之和（夹取之前）。
func TestProfileTraces(t *testing.T) {
	var burst []Hour
	for i := 0; i < 8; i++ { // nmap 式：一个小时里碰多端口
		burst = append(burst, hr(10, "a", ScenarioMultiPort, 40), hr(10, "a", ScenarioProtocolJunk, 60))
	}
	var sweep []Hour // masscan 式：多台服务器、整天、高速率、多种场景
	for h := 0; h < 30; h++ {
		for _, s := range []string{"a", "b", "c", "d"} {
			sweep = append(sweep, hr(h, s, ScenarioRealityReject, 400), hr(h, s, ScenarioTLSGarbage, 300), hr(h, s, ScenarioMultiPort, 5))
		}
	}
	var loris []Hour // 慢速：低速率但连续、全天
	for h := 0; h < 48; h++ {
		loris = append(loris, hr(h, "a", ScenarioSlowHandshake, 6))
	}
	var typo []Hour // 真用户输错一次：少量、认证成功过
	typo = append(typo, hr(2, "a", ScenarioRealityReject, 2), Hour{Start: t0.Add(3 * time.Hour), Server: "a", Scenario: ScenarioRealityReject, Count: 1, Authenticated: true})

	cases := []struct {
		name    string
		in      Input
		minBand Band
		maxBand Band
		must    []string
		mustNot []string
	}{
		{"nmap burst on a domestic cloud host", Input{Hours: burst, Class: dc(true, ipintel.ConfHigh), PanelAccounts: NoPanelData}, BandHigh, BandSevere, []string{"multi_port", "probe_traffic", "net_domestic_datacenter"}, []string{"node_authenticated", "sustained"}},
		{"masscan sweep over four servers", Input{Hours: sweep, Class: dc(false, ipintel.ConfHigh), PanelAccounts: NoPanelData}, BandSevere, BandSevere, []string{"server_spread", "rate_peak", "sustained", "round_the_clock", "scenario_variety"}, []string{"recurring"}},
		{"slow loris, low rate but nonstop", Input{Hours: loris, Class: ipintel.Class{Kind: ipintel.KindUnknown}, PanelAccounts: NoPanelData}, BandWatch, BandElevated, []string{"sustained", "probe_traffic"}, []string{"rate_peak", "multi_port"}},
		{"real user mistyped once", Input{Hours: typo, Class: ipintel.Class{Kind: ipintel.KindISP, Domestic: true}, PanelAccounts: NoPanelData}, BandLow, BandLow, []string{"node_authenticated"}, []string{"net_scanner", "sustained"}},
		{"known research scanner, a single probe", Input{Hours: []Hour{hr(1, "a", ScenarioProtocolJunk, 3)}, Class: ipintel.Class{Kind: ipintel.KindScanner, Confidence: ipintel.ConfHigh}, PanelAccounts: NoPanelData}, BandWatch, BandElevated, []string{"net_scanner", "probe_traffic"}, nil},
		{"home broadband probe once", Input{Hours: []Hour{hr(1, "a", ScenarioProtocolJunk, 3)}, Class: ipintel.Class{Kind: ipintel.KindISP, Domestic: true}, PanelAccounts: NoPanelData}, BandLow, BandLow, []string{"probe_traffic"}, []string{"net_scanner", "net_domestic_datacenter"}},
	}
	for _, c := range cases {
		r := Profile(c.in)
		got := codes(r)
		for _, m := range c.must {
			if _, ok := got[m]; !ok {
				t.Errorf("%s：缺证据 %s（有 %v）", c.name, m, got)
			}
		}
		for _, m := range c.mustNot {
			if _, ok := got[m]; ok {
				t.Errorf("%s：不该有证据 %s", c.name, m)
			}
		}
		rank := map[Band]int{BandLow: 0, BandWatch: 1, BandElevated: 2, BandHigh: 3, BandSevere: 4}
		if rank[r.Band] < rank[c.minBand] || rank[r.Band] > rank[c.maxBand] {
			t.Errorf("%s：评分 %d 档 %s，期望 %s–%s", c.name, r.Score, r.Band, c.minBand, c.maxBand)
		}
		sum := 0
		for _, e := range r.Evidence {
			sum += e.Points
			if e.Detail == "" || e.Code == "" {
				t.Errorf("%s：证据要有编号与说明 %+v", c.name, e)
			}
		}
		if want := max(0, min(100, sum)); r.Score != want {
			t.Errorf("%s：分数 %d 应等于证据之和 %d", c.name, r.Score, want)
		}
		if r.Band != BandOf(r.Score) {
			t.Errorf("%s：档位与评分不一致", c.name)
		}
	}
}

// 联合画像（DEF-304）：同一份行为，节点见过认证成功或同地址有真用户登录过面板，风险下降；共享出口不算佐证。
func TestJointProfileCorroboration(t *testing.T) {
	base := []Hour{hr(1, "a", ScenarioRealityReject, 60), hr(2, "a", ScenarioProtocolJunk, 60), hr(3, "a", ScenarioHandshakeReset, 60)}
	cls := dc(false, ipintel.ConfHigh)
	plain := Profile(Input{Hours: base, Class: cls, PanelAccounts: NoPanelData})

	login := Profile(Input{Hours: base, Class: cls, PanelAccounts: 1})
	if login.Score != plain.Score-30 || codes(login)["panel_login"] != -30 {
		t.Fatalf("有账号从这个地址登录过面板应降 30 分：%d → %d", plain.Score, login.Score)
	}
	for _, n := range []int{1, 4} {
		if got := Profile(Input{Hours: base, Class: cls, PanelAccounts: n}); codes(got)["panel_login"] != -30 {
			t.Fatalf("%d 个账号仍算佐证", n)
		}
	}
	shared := Profile(Input{Hours: base, Class: cls, PanelAccounts: 5})
	if shared.Score != plain.Score {
		t.Fatalf("5 个以上账号是共享出口，不降分：%d vs %d", shared.Score, plain.Score)
	}
	if p, ok := codes(shared)["panel_shared"]; !ok || p != 0 {
		t.Fatal("共享出口要留一条 0 分的证据说明为什么没降")
	}
	if _, ok := codes(Profile(Input{Hours: base, Class: cls, PanelAccounts: 0}))["panel_login"]; ok {
		t.Fatal("查过但没有账号：不该有面板佐证")
	}
	if _, ok := codes(plain)["panel_login"]; ok {
		t.Fatal("没数据（-1）不该出任何面板佐证")
	}

	authed := append([]Hour{{Start: t0.Add(4 * time.Hour), Server: "a", Scenario: ScenarioRealityReject, Count: 1, Authenticated: true}}, base...)
	a := Profile(Input{Hours: authed, Class: cls, PanelAccounts: NoPanelData})
	if codes(a)["node_authenticated"] != -60 || a.Score >= plain.Score {
		t.Fatalf("节点见过认证成功应降 60 分：%d → %d", plain.Score, a.Score)
	}
	// 两路佐证叠加但分数不会低于 0
	both := Profile(Input{Hours: authed, Class: ipintel.Class{Kind: ipintel.KindISP}, PanelAccounts: 2})
	if both.Score != 0 || both.Band != BandLow {
		t.Fatalf("应夹到 0：%+v", both)
	}
}

// 一个来源同时碰多台服务器与多个入站，比只碰一台风险高；每条证据只加一次（阶梯取最高档，不叠加）。
func TestEvidenceLadderPicksOneTier(t *testing.T) {
	r := Profile(Input{Hours: []Hour{hr(1, "a", 1, 5000), hr(1, "b", 1, 5000), hr(1, "c", 1, 5000), hr(1, "d", 1, 5000)}, Inbounds: 9, PanelAccounts: NoPanelData})
	n := 0
	for _, e := range r.Evidence {
		if e.Code == "rate_peak" || e.Code == "server_spread" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("阶梯类证据每类一条：%+v", r.Evidence)
	}
	if got := codes(r); got["rate_peak"] != 20 || got["server_spread"] != 20 || got["inbound_spread"] != 10 {
		t.Fatalf("取最高档：%v", got)
	}
}

func TestBandBoundaries(t *testing.T) {
	for score, want := range map[int]Band{0: BandLow, 19: BandLow, 20: BandWatch, 39: BandWatch, 40: BandElevated, 59: BandElevated, 60: BandHigh, 79: BandHigh, 80: BandSevere, 100: BandSevere} {
		if got := BandOf(score); got != want {
			t.Errorf("%d → %s，应为 %s", score, got, want)
		}
	}
}

func TestNetworkTiers(t *testing.T) {
	h := []Hour{hr(1, "a", ScenarioProtocolJunk, 1)}
	pts := func(c ipintel.Class) map[string]int {
		return codes(Profile(Input{Hours: h, Class: c, PanelAccounts: NoPanelData}))
	}
	if pts(dc(true, ipintel.ConfHigh))["net_domestic_datacenter"] != 25 || pts(dc(true, ipintel.ConfMedium))["net_domestic_datacenter"] != 15 {
		t.Fatal("国内机房分档不对")
	}
	if pts(dc(false, ipintel.ConfHigh))["net_overseas_datacenter"] != 10 || pts(dc(false, ipintel.ConfMedium))["net_overseas_datacenter"] != 5 {
		t.Fatal("海外机房分档不对")
	}
	for _, k := range []ipintel.Kind{ipintel.KindISP, ipintel.KindMobile, ipintel.KindEducation, ipintel.KindUnknown, ipintel.KindPrivate} {
		for c := range pts(ipintel.Class{Kind: k, Domestic: true}) {
			if len(c) > 3 && c[:4] == "net_" {
				t.Errorf("%s 不该加网络分", k)
			}
		}
	}
}

func TestRecurringTiers(t *testing.T) {
	onDays := func(n int) []Hour {
		var hs []Hour
		for d := 0; d < n; d++ {
			hs = append(hs, hr(d*24+3, "a", ScenarioProtocolJunk, 1))
		}
		return hs
	}
	for n, want := range map[int]int{2: 0, 3: 10, 6: 10, 7: 15, 20: 15} {
		if got := codes(Profile(Input{Hours: onDays(n), PanelAccounts: NoPanelData}))["recurring"]; got != want {
			t.Errorf("%d 天：%d 分，应为 %d", n, got, want)
		}
	}
	// 连续段阶梯
	run := func(n int) []Hour {
		var hs []Hour
		for h := 0; h < n; h++ {
			hs = append(hs, hr(h, "a", ScenarioProtocolJunk, 1))
		}
		return hs
	}
	for n, want := range map[int]int{5: 0, 6: 10, 23: 10, 24: 15} {
		if got := codes(Profile(Input{Hours: run(n), PanelAccounts: NoPanelData}))["sustained"]; got != want {
			t.Errorf("连续 %d 小时：%d 分，应为 %d", n, got, want)
		}
	}
}

// 每个阈值的两侧：刚好差一点不触发，刚好到了触发，分值精确。
func TestThresholdBoundaries(t *testing.T) {
	one := func(sc int, n int64) []Hour { return []Hour{hr(1, "a", sc, n)} }
	type c struct {
		name string
		in   Input
		code string
		want int // 0 = 不该有这条证据
	}
	manyServers := func(n int) []Hour {
		var hs []Hour
		for i := 0; i < n; i++ {
			hs = append(hs, hr(1, string(rune('a'+i)), ScenarioProtocolJunk, 1))
		}
		return hs
	}
	manyScenarios := func(n int) []Hour {
		var hs []Hour
		for _, sc := range []int{ScenarioTLSGarbage, ScenarioSlowHandshake, ScenarioThrottled, ScenarioReplayHit}[:n] {
			hs = append(hs, hr(1, "a", sc, 1))
		}
		return hs
	}
	hoursOfDay := func(n int) []Hour {
		var hs []Hour
		for h := 0; h < n; h++ {
			hs = append(hs, hr(h*25, "a", ScenarioProtocolJunk, 1)) // 隔开，避免连续段
		}
		return hs
	}
	cases := []c{
		{"peak 49", Input{Hours: one(ScenarioProtocolJunk, 49), PanelAccounts: NoPanelData}, "rate_peak", 0},
		{"peak 50", Input{Hours: one(ScenarioProtocolJunk, 50), PanelAccounts: NoPanelData}, "rate_peak", 5},
		{"peak 199", Input{Hours: one(ScenarioProtocolJunk, 199), PanelAccounts: NoPanelData}, "rate_peak", 5},
		{"peak 200", Input{Hours: one(ScenarioProtocolJunk, 200), PanelAccounts: NoPanelData}, "rate_peak", 10},
		{"peak 999", Input{Hours: one(ScenarioProtocolJunk, 999), PanelAccounts: NoPanelData}, "rate_peak", 10},
		{"peak 1000", Input{Hours: one(ScenarioProtocolJunk, 1000), PanelAccounts: NoPanelData}, "rate_peak", 20},
		{"auth fail", Input{Hours: one(ScenarioAuthFail, 1), PanelAccounts: NoPanelData}, "auth_attack", 15},
		{"replay", Input{Hours: one(ScenarioReplayHit, 1), PanelAccounts: NoPanelData}, "auth_attack", 15},
		{"fallback", Input{Hours: one(ScenarioFallbackAbuse, 1), PanelAccounts: NoPanelData}, "fallback_abuse", 10},
		{"one server", Input{Hours: manyServers(1), PanelAccounts: NoPanelData}, "server_spread", 0},
		{"two servers", Input{Hours: manyServers(2), PanelAccounts: NoPanelData}, "server_spread", 10},
		{"three servers", Input{Hours: manyServers(3), PanelAccounts: NoPanelData}, "server_spread", 10},
		{"four servers", Input{Hours: manyServers(4), PanelAccounts: NoPanelData}, "server_spread", 20},
		{"two scenarios", Input{Hours: manyScenarios(2), PanelAccounts: NoPanelData}, "scenario_variety", 0},
		{"three scenarios", Input{Hours: manyScenarios(3), PanelAccounts: NoPanelData}, "scenario_variety", 10},
		{"level 2", Input{Hours: []Hour{{Start: t0, Server: "a", Scenario: 1, Count: 1, MaxLevel: 2}}, PanelAccounts: NoPanelData}, "node_escalated", 0},
		{"level 3", Input{Hours: []Hour{{Start: t0, Server: "a", Scenario: 1, Count: 1, MaxLevel: 3}}, PanelAccounts: NoPanelData}, "node_escalated", 10},
		{"17 clock hours", Input{Hours: hoursOfDay(17), PanelAccounts: NoPanelData}, "round_the_clock", 0},
		{"18 clock hours", Input{Hours: hoursOfDay(18), PanelAccounts: NoPanelData}, "round_the_clock", 10},
		{"4 inbounds", Input{Hours: one(1, 1), Inbounds: 4, PanelAccounts: NoPanelData}, "inbound_spread", 0},
		{"5 inbounds", Input{Hours: one(1, 1), Inbounds: 5, PanelAccounts: NoPanelData}, "inbound_spread", 10},
		{"scanner", Input{Hours: one(1, 1), Class: ipintel.Class{Kind: ipintel.KindScanner, Confidence: ipintel.ConfMedium}, PanelAccounts: NoPanelData}, "net_scanner", 30},
		{"7 creds", Input{Hours: creds(7, 5), PanelAccounts: NoPanelData}, "cred_rotate", 0},
		{"8 creds", Input{Hours: creds(8, 5), PanelAccounts: NoPanelData}, "cred_rotate", 25},
		{"creds max over hours", Input{Hours: append(creds(2, 5), creds(9, 1)...), PanelAccounts: NoPanelData}, "cred_rotate", 25},
		{"creds not summed over hours", Input{Hours: append(creds(4, 1), creds(4, 1)...), PanelAccounts: NoPanelData}, "cred_rotate", 0},
		{"creds outside auth_fail ignored", Input{Hours: []Hour{{Start: t0, Server: "a", Scenario: ScenarioReplayHit, Count: 5, DistinctCredentials: 20}}, PanelAccounts: NoPanelData}, "cred_rotate", 0},
		{"reality not tls", Input{Hours: reality(RealityDetailNotTLS, 1), PanelAccounts: NoPanelData}, "reality_not_tls", 10},
		{"reality version", Input{Hours: reality(RealityDetailVersion, 1), PanelAccounts: NoPanelData}, "reality_not_tls", 10},
		{"reality sni", Input{Hours: reality(RealityDetailSNI, 1), PanelAccounts: NoPanelData}, "reality_sni", 5},
		{"reality sni not tls", Input{Hours: reality(RealityDetailSNI, 1), PanelAccounts: NoPanelData}, "reality_not_tls", 0},
		{"reality auth detail", Input{Hours: reality(5, 9), PanelAccounts: NoPanelData}, "reality_not_tls", 0},
		{"reality no detail", Input{Hours: reality(0, 9), PanelAccounts: NoPanelData}, "reality_sni", 0},
		{"detail outside reality ignored", Input{Hours: []Hour{{Start: t0, Server: "a", Scenario: ScenarioTLSGarbage, Count: 5, Detail: RealityDetailNotTLS}}, PanelAccounts: NoPanelData}, "reality_not_tls", 0},
	}
	for _, tc := range cases {
		got, ok := codes(Profile(tc.in))[tc.code]
		if tc.want == 0 && ok || tc.want != 0 && got != tc.want {
			t.Errorf("%s：%s 得 %d（有=%v），应为 %d", tc.name, tc.code, got, ok, tc.want)
		}
	}
	// 不同钟点的构造确实隔开了（防止测试自己写错）
	if f := Extract(hoursOfDay(18)); f.HourOfDayUsed != 18 || f.Streak != 1 {
		t.Fatalf("构造 %+v", f)
	}
	if f := Extract(append(reality(RealityDetailNotTLS, 3), reality(RealityDetailVersion, 4)...)); f.RealityNotTLS != 7 || f.RealitySNI != 0 {
		t.Fatalf("REALITY 子原因累计 %+v", f)
	}
}

// 只有一种凭据却反复认证失败：给 0 分的证据（运营线索），不是 cred_rotate；凭据数没报（0）时什么都不给。
func TestCredentialStaleIsZeroPointLead(t *testing.T) {
	ev := func(in Input) (Evidence, bool) {
		for _, e := range Profile(in).Evidence {
			if e.Code == "cred_stale" {
				return e, true
			}
		}
		return Evidence{}, false
	}
	if _, ok := ev(Input{Hours: creds(1, 19), PanelAccounts: NoPanelData}); ok {
		t.Fatal("19 次不到门槛")
	}
	e, ok := ev(Input{Hours: creds(1, 20), PanelAccounts: NoPanelData})
	if !ok || e.Points != 0 || !strings.Contains(e.Detail, "20 次") {
		t.Fatalf("20 次同一凭据应给 0 分证据：%+v %v", e, ok)
	}
	if _, ok := ev(Input{Hours: creds(0, 500), PanelAccounts: NoPanelData}); ok {
		t.Fatal("节点没报凭据数时不该判过期订阅")
	}
	if _, ok := ev(Input{Hours: creds(2, 500), PanelAccounts: NoPanelData}); ok {
		t.Fatal("两种凭据不是同一个账号在重连")
	}
	if got := Profile(Input{Hours: creds(1, 20), PanelAccounts: NoPanelData}).Score; got != bruteforcePoints {
		t.Fatalf("过期订阅只剩认证失败那 %d 分：%d", bruteforcePoints, got)
	}
}

func creds(n, count int64) []Hour {
	return []Hour{{Start: t0, Server: "a", Scenario: ScenarioAuthFail, Count: count, DistinctCredentials: n}}
}

func reality(detail int, count int64) []Hour {
	return []Hour{{Start: t0, Server: "a", Scenario: ScenarioRealityReject, Count: count, Detail: detail}}
}
