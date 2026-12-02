package protocol

import (
	"encoding/json"
	"slices"
	"testing"
)

// h2 传输（Xray network=h2，sing-box 叫 http，mihomo 叫 h2）：只在 TLS 或 REALITY 之上有客户端能连。

func TestH2TransportAccepted(t *testing.T) {
	cases := []struct{ name, nodeType, raw string }{
		{"vless TLS", "vless", `{"network":"h2","tls":1,"cert_mode":"acme","network_settings":{"path":"/h2","headers":{"Host":"cdn.example.com"}}}`},
		{"vless TLS 手填证书不填 path", "vless", `{"network":"h2","tls":1,"cert_mode":"file","cert_path":"` + testCertPath + `","key_path":"` + testKeyPath + `"}`},
		{"vless REALITY", "vless", `{"network":"h2","tls":2,"network_settings":{"path":"/h2"},` + parityRealitySettings() + `}`},
		{"vmess TLS", "vmess", `{"network":"h2","tls":1,"cert_mode":"acme","network_settings":{"path":"/h2"}}`},
		{"trojan TLS", "trojan", `{"network":"h2","tls":1,"cert_mode":"acme","network_settings":{"path":"/h2"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if v, fields := Validate(tc.nodeType, 443, json.RawMessage(tc.raw)); v != 1 || len(fields) != 0 {
				t.Fatalf("version=%d fields=%#v", v, fields)
			}
		})
	}
}

func TestH2TransportRejected(t *testing.T) {
	cases := []struct{ name, nodeType, raw, field string }{
		{"vless 不加密", "vless", `{"network":"h2","tls":0}`, "protocol_config.network"},
		{"vmess 不加密", "vmess", `{"network":"h2","tls":0}`, "protocol_config.network"},
		{"vless path 不以 / 开头", "vless", `{"network":"h2","tls":1,"cert_mode":"acme","network_settings":{"path":"h2"}}`, "protocol_config.network_settings.path"},
		{"trojan path 不以 / 开头", "trojan", `{"network":"h2","tls":1,"cert_mode":"acme","network_settings":{"path":"h2"}}`, "protocol_config.network_settings.path"},
		{"vless REALITY 的 vision 流控不能挂 h2", "vless", `{"network":"h2","tls":2,"flow":"xtls-rprx-vision",` + parityRealitySettings() + `}`, "protocol_config.flow"},
		{"vless TLS 的 vision 流控不能挂 h2", "vless", `{"network":"h2","tls":1,"cert_mode":"acme","flow":"xtls-rprx-vision"}`, "protocol_config.flow"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, fields := Validate(tc.nodeType, 443, json.RawMessage(tc.raw))
			if fields[tc.field] == "" {
				t.Fatalf("want an error on %s, got %#v", tc.field, fields)
			}
		})
	}
}

// 表单里 network_settings.path / headers.Host 要翻成内核的扁平 path / host，
// pdnd 的 parseH2Transport 读的就是这两个键。
func TestH2TransportKernelShape(t *testing.T) {
	for _, nodeType := range []string{"vless", "vmess", "trojan"} {
		kernel := toKernelConfig(nodeType, map[string]any{
			"network": "h2", "tls": float64(1), "cert_mode": "acme",
			"network_settings": map[string]any{"path": "/h2", "headers": map[string]any{"Host": "cdn.example.com"}},
		})
		if kernel["network"] != "h2" || kernel["path"] != "/h2" || kernel["host"] != "cdn.example.com" {
			t.Fatalf("%s: h2 settings not translated: %#v", nodeType, kernel)
		}
	}
}

func TestH2TransportInSchemas(t *testing.T) {
	for _, s := range Schemas() {
		switch s.NodeType {
		case "vless", "vmess", "trojan":
			if !slices.Contains(s.Enums["network"], "h2") {
				t.Errorf("%s: network options %v lack h2", s.NodeType, s.Enums["network"])
			}
			for _, key := range []string{"network_settings.path", "network_settings.headers.Host"} {
				field := findField(s, key)
				if field == nil || !slices.Contains(field.ShowIf["network"], "h2") {
					t.Errorf("%s: %s must show for h2, got %#v", s.NodeType, key, field)
				}
			}
		}
	}
}

func TestRealityAcceptsH2(t *testing.T) {
	fields := map[string]string{}
	validateRealityNetwork(fields, "h2")
	if len(fields) != 0 {
		t.Fatalf("REALITY should accept h2: %#v", fields)
	}
	validateRealityNetwork(fields, "ws")
	if fields["protocol_config.network"] == "" {
		t.Fatal("REALITY must still reject ws")
	}
}
