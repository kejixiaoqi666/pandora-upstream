package kernel

import (
	"encoding/json"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// 面板配置文档把 server_port、protocol、分流键与节点总带宽摊在顶层（node/config_apply.go 整份当 Raw），
// fless、fraw 的严格白名单必须放行这些编排键，同时仍拒绝订阅专用键与别的未知键。
func TestStrictAdaptersAcceptPanelConfigEnvelope(t *testing.T) {
	envelope := map[string]any{"server_port": 443, "protocol": "x", "outbounds": []any{}, "routes": []any{}, "final": "direct",
		"speed_limit_kbps": json.Number("8000"), "bandwidth_limit_mbps": json.Number("300"), "listen_ip": "192.0.2.10"}

	fless, _, _ := anyTLSRealityRaw(t, "decoy.example.test:443")
	fless["wire_version"] = 1
	fraw := map[string]any{"wire_version": 1, "mode": "datachannel", "tls": true, "network": "tcp",
		"cert_mode": "self", "cert_pem": "pem", "key_pem": "pem"}

	for _, tc := range []struct {
		protocol string
		port     int
		raw      map[string]any
		adapter  Adapter
		extra    string
	}{
		{"fless", 443, fless, &flessAdapter{}, "public_key"},
		{"fraw", 8443, fraw, &frawAdapter{}, "candidate_ips"},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			raw := map[string]any{}
			for k, v := range tc.raw {
				raw[k] = v
			}
			for k, v := range envelope {
				raw[k] = v
			}
			spec := InboundSpec{Config: core.InboundConfig{Protocol: tc.protocol, Port: tc.port, Raw: raw}}
			if err := tc.adapter.Validate(spec); err != nil {
				t.Fatal("配置文档公共键被拒绝：", err)
			}
			raw[tc.extra] = "x"
			if err := tc.adapter.Validate(spec); err == nil {
				t.Fatalf("订阅专用键 %s 不应被节点接受", tc.extra)
			}
		})
	}
}

// fraw 的 mode 只认 datachannel 与 media（媒体模式见 docs/protocols/fraw.md 5.2）。
func TestFrawModeValidation(t *testing.T) {
	for mode, ok := range map[string]bool{"datachannel": true, "media": true, "srtp": false, "": false} {
		raw := map[string]any{"wire_version": 1, "mode": mode, "tls": true, "cert_mode": "self", "cert_pem": "pem", "key_pem": "pem"}
		err := (&frawAdapter{}).Validate(InboundSpec{Config: core.InboundConfig{Protocol: "fraw", Port: 8443, Raw: raw}})
		if (err == nil) != ok {
			t.Fatalf("mode=%q err=%v", mode, err)
		}
	}
	// 面板文档带 network=tcp（11-15 跨机验收发现原白名单漏了它，fraw 入站起不来）；别的取值拒绝。
	for network, ok := range map[string]bool{"tcp": true, "udp": false} {
		raw := map[string]any{"wire_version": 1, "mode": "datachannel", "tls": true, "network": network, "cert_mode": "self", "cert_pem": "pem", "key_pem": "pem"}
		err := (&frawAdapter{}).Validate(InboundSpec{Config: core.InboundConfig{Protocol: "fraw", Port: 8443, Raw: raw}})
		if (err == nil) != ok {
			t.Fatalf("network=%q err=%v", network, err)
		}
	}
}
