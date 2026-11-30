package defprofile

import "testing"

// 扫描工具指纹只是佐证：单独一项只到 watch，不到自动处置档，也不顺带记 probe_traffic。
func TestScannerFPAloneIsWatchOnly(t *testing.T) {
	r := Profile(Input{Hours: []Hour{hr(1, "a", ScenarioScannerFP, 40)}, PanelAccounts: NoPanelData})
	got := codes(r)
	if got["scanner_fp"] != 25 || len(got) != 1 {
		t.Fatalf("只该有 scanner_fp 一项 25 分：%v", got)
	}
	if r.Score != 25 || r.Band != BandWatch {
		t.Fatalf("单独指纹应停在 watch：%d %s", r.Score, r.Band)
	}
}

// 次数不放大分值（一轮 nmap 会发几十个 ClientHello），和握手层的探测异常叠加才往上走；认证成功过的来源仍被拉回。
func TestScannerFPStacksButIsOutweighedByEvidence(t *testing.T) {
	hours := []Hour{hr(1, "a", ScenarioScannerFP, 1), hr(1, "a", ScenarioRealityReject, 30), hr(1, "a", ScenarioMultiPort, 2)}
	r := Profile(Input{Hours: hours, PanelAccounts: NoPanelData})
	got := codes(r)
	if got["scanner_fp"] != 25 || got["probe_traffic"] != 10 || got["multi_port"] != 35 || got["scenario_variety"] != 10 {
		t.Fatalf("各项应各算一次：%v", got)
	}
	if r.Score != 80 || r.Band != AutoBand {
		t.Fatalf("三类异常叠加应到 severe：%d %s", r.Score, r.Band)
	}

	authed := append(hours, Hour{Start: t0, Server: "a", Scenario: ScenarioTLSGarbage, Count: 1, Authenticated: true})
	r = Profile(Input{Hours: authed, PanelAccounts: NoPanelData})
	if codes(r)["node_authenticated"] != -60 || r.Band == AutoBand {
		t.Fatalf("认证成功过的来源不该被自动处置：%d %s", r.Score, r.Band)
	}
}
