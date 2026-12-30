package v6core

import (
	"slices"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

func TestDecideWorkersHYBandwidthGate(t *testing.T) {
	autoCfg, err := ParseWorkersSpec("auto")
	if err != nil {
		t.Fatal(err)
	}
	const reason = "hy2_directional_bandwidth_limit"
	check := func(name string, spec *TranslatedInbound, want int, wantReason string) {
		t.Helper()
		dec := decideWorkers(spec, nil, autoCfg, 4)
		if dec.Effective != want || dec.FallbackReason != wantReason {
			t.Fatalf("%s dec=%+v want eff=%d reason=%q", name, dec, want, wantReason)
		}
		if want == 1 && slices.Contains(appendWorkerArgs(append([]string(nil), spec.Args...), dec), "--workers") {
			t.Fatalf("%s passed --workers on fallback", name)
		}
	}
	for _, proto := range []string{"hysteria2", "hy3"} {
		for _, tc := range []struct {
			name, reason string
			extra        map[string]any
			eff          int
		}{
			{"zero_both", "", map[string]any{"up_mbps": 0, "down_mbps": 0}, 4},
			{"up_only", reason, map[string]any{"up_mbps": 100}, 1},
			{"down_only", reason, map[string]any{"down_mbps": 200}, 1},
			{"asymmetric_max", reason, map[string]any{"up_mbps": 1, "down_mbps": 100000}, 1},
		} {
			raw := map[string]any{"network": "udp", "cert_path": "/tmp/c.pem", "key_path": "/tmp/k.pem"}
			for k, v := range tc.extra {
				raw[k] = v
			}
			spec, err := TranslateInbound(&core.InboundConfig{Protocol: proto, Port: 8446, Raw: raw}, nil)
			if err != nil {
				t.Fatalf("%s/%s translate: %v", proto, tc.name, err)
			}
			check(proto+"/"+tc.name, spec, tc.eff, tc.reason)
		}
	}
	check("eq_up_pos", &TranslatedInbound{Protocol: "hysteria2", Args: []string{"--proto", "hy2", "--hy2-up-mbps=10"}}, 1, reason)
	check("eq_down_zero", &TranslatedInbound{Protocol: "hysteria2", Args: []string{"--proto", "hy2", "--hy2-down-mbps=0"}}, 4, "")
	check("split_zero_then_pos", &TranslatedInbound{Protocol: "hysteria2", Args: []string{"--proto", "hy2", "--hy2-up-mbps", "0", "--hy2-down-mbps", "50"}}, 1, reason)
}
