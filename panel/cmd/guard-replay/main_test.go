package main

import (
	"strings"
	"testing"
	"time"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
)

func TestReplayConverterAndReportFormat(t *testing.T) {
	ds := datasetFile{
		Generated: "2026-12-09",
		Users: []datasetUser{
			{
				ID:          "U-SYN-NORMAL",
				Label:       "复核后移出",
				LabelReason: "synthetic own-exit proxy user",
				Verdict:     &datasetVerdict{Verdict: "would_ban", Score: 100, Rules: 5, Strong: true},
				Usage30d: []datasetUsageDay{
					{Day: "2026-12-01", GB: 10}, {Day: "2026-12-03", GB: 8},
					{Day: "2026-12-05", GB: 9}, {Day: "2026-12-07", GB: 11}, {Day: "2026-12-08", GB: 12},
				},
				Subscriptions: []datasetSub{{Status: "active"}},
				Fetches: []datasetFetch{
					{IP: datasetFetchIP{ID: "IP-own-1", Net: "NET-own", V: 4, Own: true}, UA: "clash-verge/v2.5", Family: "clash", Result: "ok", At: "2026-12-08T10:00:00Z"},
					{IP: datasetFetchIP{ID: "IP-blk-1", Net: "NET-blk", V: 4, Blacklist: true}, UA: "clash-verge/v2.5", Family: "clash", Result: "ok", At: "2026-11-21T10:00:00Z"},
				},
				NodeAccessTotal: 200,
				NodeAccess: []datasetNodeAccess{
					{Day: "2026-12-08", SrcNet: "SRC-home", Geo: "中国 广东省 电信", NetworkKind: "residential", Dst: "D-1"},
				},
			},
			{
				ID:            "U-SYN-INSIDER",
				Label:         "运营认定内鬼",
				LabelReason:   "synthetic intel hit",
				Usage30d:      []datasetUsageDay{{Day: "2026-12-08", GB: 0}},
				Subscriptions: []datasetSub{{Status: "active"}},
				Fetches: []datasetFetch{
					{IP: datasetFetchIP{ID: "IP-risk-1", Net: "NET-risk", V: 4, InsiderSrc: true}, UA: "Clash.Meta/v2.0", Family: "clash", Result: "ok", At: "2026-12-08T01:00:00Z"},
					{IP: datasetFetchIP{ID: "IP-risk-1", Net: "NET-risk", V: 4, InsiderSrc: true}, UA: "Clash.Meta/v2.0", Family: "clash", Result: "ok", At: "2026-12-08T02:00:00Z"},
				},
			},
		},
	}

	now := parseRefTime(ds.Generated)
	if now.Year() != 2026 || now.Month() != time.December {
		t.Fatalf("unexpected ref time: %v", now)
	}
	meta := buildGlobalIPMeta(ds.Users)
	byID := map[string]datasetUser{}
	for _, u := range ds.Users {
		byID[u.ID] = u
	}
	v1 := toV2Input(now, ds.Users[0], meta)
	v2 := toV2Input(now, ds.Users[1], meta)
	if len(v1.Fetches) != 2 || v1.Node.DomesticProvinces != 1 {
		t.Fatalf("unexpected converted input: fetches=%d provs=%d", len(v1.Fetches), v1.Node.DomesticProvinces)
	}
	res := securitysvc.EvalBatchV2(now, []securitysvc.V2AccountInput{v1, v2}, securitysvc.DefaultV2Config())
	if len(res) != 2 || res[0].Disposition != securitysvc.V2DispositionNone || res[1].Disposition != securitysvc.V2DispositionInsiderCandidate {
		t.Fatalf("unexpected batch replay results: %+v", res)
	}
	report := renderReport(ds, byID, res)
	if !strings.Contains(report, "分群命中与误伤总表") || !strings.Contains(report, "防循环论证说明与独立交叉证据命中拆解") {
		t.Fatalf("report format missing sections:\n%s", report)
	}
	if _, err := parseFlags([]string{}); err == nil {
		t.Fatal("missing -data flag must return an error instead of falling back to local path")
	}
	if cfg, err := parseFlags([]string{"-data", "/tmp/sample.json", "-md", "/tmp/out.md"}); err != nil || cfg.dataPath != "/tmp/sample.json" || cfg.outMD != "/tmp/out.md" {
		t.Fatalf("unexpected parseFlags output: cfg=%+v err=%v", cfg, err)
	}
}
