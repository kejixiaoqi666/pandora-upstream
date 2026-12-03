package defprofile

import "testing"

// 内核层判定的端口扫描：一次标记（事件数 1）就到 severe，这是自动 L4 的门槛；佐证照样能把它拉回来。
func TestSynScanAloneIsSevere(t *testing.T) {
	r := Profile(Input{Hours: []Hour{hr(1, "a", ScenarioSynScan, 1)}, PanelAccounts: NoPanelData})
	if got := codes(r); got["syn_scan"] != 80 || len(got) != 1 {
		t.Fatalf("只该有 syn_scan 一项 80 分：%v", got)
	}
	if r.Score != 80 || r.Band != AutoBand {
		t.Fatalf("单独一次标记应到自动处置档：%d %s", r.Score, r.Band)
	}
}

func TestSynScanEvidenceCanBeOutweighed(t *testing.T) {
	hours := []Hour{hr(1, "a", ScenarioSynScan, 1), {Start: t0, Server: "a", Scenario: ScenarioTLSGarbage, Count: 3, Authenticated: true}}
	r := Profile(Input{Hours: hours, PanelAccounts: NoPanelData})
	if got := codes(r); got["syn_scan"] != 80 || got["node_authenticated"] != -60 {
		t.Fatalf("认证成功过的来源应有 −60：%v", got)
	}
	if r.Band == AutoBand {
		t.Fatalf("认证成功过的来源不该被判到自动处置档：%d %s", r.Score, r.Band)
	}
	r = Profile(Input{Hours: []Hour{hr(1, "a", ScenarioSynScan, 1)}, PanelAccounts: 2})
	if got := codes(r); got["panel_login"] != -30 || r.Band == AutoBand {
		t.Fatalf("有面板登录佐证也不该自动处置：%v %d", got, r.Score)
	}
}

func TestSynScanDoesNotCountAsProbeTraffic(t *testing.T) {
	got := codes(Profile(Input{Hours: []Hour{hr(1, "a", ScenarioSynScan, 1)}, PanelAccounts: NoPanelData}))
	if _, ok := got["probe_traffic"]; ok {
		t.Fatal("syn_scan 不该顺带记 probe_traffic（那是握手层的异常）")
	}
	// 与别的场景同时出现：每项各算一次，总分夹在 100
	hours := []Hour{hr(1, "a", ScenarioSynScan, 1), hr(1, "a", ScenarioMultiPort, 4), hr(1, "a", ScenarioAuthFail, 9)}
	r := Profile(Input{Hours: hours, PanelAccounts: NoPanelData})
	if r.Score != maxScore {
		t.Fatalf("总分应夹到 %d：%d", maxScore, r.Score)
	}
}
