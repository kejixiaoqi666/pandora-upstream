package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

// VLESS / VMess 的普通 TLS（xboard 的 tls=1）：证书来源同 Trojan，节点端 pdnd 已支持 tcp / ws / httpupgrade / grpc 上的 TLS。

func TestStreamPlainTLSAccepted(t *testing.T) {
	cases := []struct{ name, nodeType, raw string }{
		{"vless 自动申请 tcp", "vless", `{"network":"tcp","tls":1,"cert_mode":"acme"}`},
		{"vless 自动申请 + Vision", "vless", `{"network":"tcp","tls":1,"cert_mode":"acme","flow":"xtls-rprx-vision"}`},
		{"vless 手填证书 ws", "vless", `{"network":"ws","tls":1,"cert_mode":"file","cert_path":"` + testCertPath + `","key_path":"` + testKeyPath + `","network_settings":{"path":"/ws"}}`},
		{"vless grpc", "vless", `{"network":"grpc","tls":1,"cert_mode":"acme"}`},
		{"vless DNS-01", "vless", `{"network":"tcp","tls":1,"cert_mode":"acme",` + cfDNS + `}`},
		{"vless 带 SNI 与跳过校验（手填）", "vless", `{"network":"tcp","tls":1,"cert_mode":"file","cert_path":"` + testCertPath + `","key_path":"` + testKeyPath + `","tls_settings":{"server_name":"a.example.com","allow_insecure":true}}`},
		{"vmess 自动申请 tcp", "vmess", `{"network":"tcp","tls":1,"cert_mode":"acme"}`},
		{"vmess 自动申请 ws", "vmess", `{"network":"ws","tls":1,"cert_mode":"acme","security":"auto"}`},
		{"vmess xhttp + TLS", "vmess", `{"network":"xhttp","tls":1,"cert_mode":"acme"}`},
		{"vmess 手填证书", "vmess", `{"network":"tcp","tls":1,"cert_mode":"file","cert_path":"` + testCertPath + `","key_path":"` + testKeyPath + `"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if v, fields := Validate(tc.nodeType, 443, json.RawMessage(tc.raw)); v != 1 || len(fields) != 0 {
				t.Fatalf("version=%d fields=%#v", v, fields)
			}
		})
	}
}

func TestStreamPlainTLSRejected(t *testing.T) {
	cases := []struct{ name, nodeType, raw, field string }{
		{"vless 没证书来源", "vless", `{"network":"tcp","tls":1}`, "protocol_config.cert_path"},
		{"vless 只给证书没给私钥", "vless", `{"network":"tcp","tls":1,"cert_mode":"file","cert_path":"` + testCertPath + `"}`, "protocol_config.cert_path"},
		{"vless 自动申请又填路径", "vless", `{"network":"tcp","tls":1,"cert_mode":"acme","cert_path":"` + testCertPath + `","key_path":"` + testKeyPath + `"}`, "protocol_config.cert_path"},
		{"vless xhttp 不支持 TLS", "vless", `{"network":"xhttp","tls":1,"cert_mode":"acme"}`, "protocol_config.network"},
		{"vless Vision 不能挂在 ws 上", "vless", `{"network":"ws","tls":1,"cert_mode":"acme","flow":"xtls-rprx-vision"}`, "protocol_config.flow"},
		{"vless 不加密时 Vision 仍不行", "vless", `{"network":"ws","tls":0,"flow":"xtls-rprx-vision"}`, "protocol_config.flow"},
		{"vless REALITY 又选了证书来源", "vless", `{"network":"tcp","tls":2,"cert_mode":"acme","reality_settings":{"dest":"www.apple.com:443","server_name":"www.apple.com","private_key":"k","public_key":"p","short_id":"0a"}}`, "protocol_config.cert_mode"},
		{"vless 不加密却选了自动申请", "vless", `{"network":"ws","tls":0,"cert_mode":"acme"}`, "protocol_config.cert_mode"},
		{"vless 证书来源乱填", "vless", `{"network":"tcp","tls":1,"cert_mode":"bogus"}`, "protocol_config.cert_mode"},
		{"vless 自动申请不能带 DNS 凭据不全", "vless", `{"network":"tcp","tls":1,"cert_mode":"acme","cert_challenge":"dns","dns_provider":"cloudflare"}`, "protocol_config.dns_env"},
		{"vmess 没证书来源", "vmess", `{"network":"tcp","tls":1}`, "protocol_config.cert_path"},
		{"vmess 不加密却选了自动申请", "vmess", `{"network":"tcp","tls":0,"cert_mode":"acme"}`, "protocol_config.cert_mode"},
		{"vmess 不支持 REALITY", "vmess", `{"network":"tcp","tls":2}`, "protocol_config.security"},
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

func TestStreamPlainTLSKernelShapeAndCertificate(t *testing.T) {
	for _, nodeType := range []string{"vless", "vmess"} {
		kernel := toKernelConfig(nodeType, map[string]any{"network": "tcp", "tls": float64(1), "cert_mode": "acme"})
		if kernel["tls"] != true {
			t.Fatalf("%s: tls=1 should translate to tls=true, got %#v", nodeType, kernel["tls"])
		}
		if _, has := kernel["security"]; has {
			t.Fatalf("%s: plain TLS must not invent a security key (only trojan needs security=none): %#v", nodeType, kernel)
		}
		if !UsesCertificate(nodeType, kernel) || CertMode(nodeType, kernel) != CertModeACME {
			t.Fatalf("%s: plain TLS with acme should use the certificate: %#v", nodeType, kernel)
		}
		off := toKernelConfig(nodeType, map[string]any{"network": "ws", "tls": float64(0)})
		if UsesCertificate(nodeType, off) {
			t.Fatalf("%s: tls=0 must not use a certificate: %#v", nodeType, off)
		}
	}
	reality := toKernelConfig("vless", map[string]any{"network": "tcp", "tls": float64(2)})
	if UsesCertificate("vless", reality) {
		t.Fatalf("REALITY must not use a certificate: %#v", reality)
	}
}

func TestStreamPlainTLSCertIdentity(t *testing.T) {
	raw := json.RawMessage(`{"network":"tcp","tls":1,"cert_mode":"acme"}`)
	for _, nodeType := range []string{"vless", "vmess"} {
		if f := ValidateCertIdentity(nodeType, "10.0.0.5", raw); f["server_host"] == "" {
			t.Fatalf("%s: a private address cannot get an ACME certificate: %#v", nodeType, f)
		}
		if f := ValidateCertIdentity(nodeType, "node1.example.com", raw); len(f) != 0 {
			t.Fatalf("%s: a public domain should pass: %#v", nodeType, f)
		}
	}
	// 不开 TLS 的 vless 不查证书名字
	if f := ValidateCertIdentity("vless", "10.0.0.5", json.RawMessage(`{"network":"ws","tls":0}`)); len(f) != 0 {
		t.Fatalf("no TLS, no certificate identity check: %#v", f)
	}
}

func TestStreamPlainTLSSchemaAndForm(t *testing.T) {
	for _, s := range Schemas() {
		if s.NodeType != "vless" && s.NodeType != "vmess" {
			continue
		}
		wantTLS := map[string][]string{"vless": {"0", "1", "2"}, "vmess": {"0", "1"}}[s.NodeType]
		if got := s.Enums["tls"]; strings.Join(got, ",") != strings.Join(wantTLS, ",") {
			t.Errorf("%s: tls options %v, want %v", s.NodeType, got, wantTLS)
		}
		for _, key := range []string{"cert_mode", "cert_challenge", "dns_provider", "dns_env", "tls_settings.server_name", "tls_settings.allow_insecure"} {
			found := false
			for _, p := range s.AllowedProperties {
				if p == key {
					found = true
				}
			}
			if !found {
				t.Errorf("%s: %s missing from allowed_properties", s.NodeType, key)
			}
		}
		mode := findField(s, "cert_mode")
		if mode == nil || len(mode.ShowIf["tls"]) != 1 || mode.ShowIf["tls"][0] != "1" {
			t.Errorf("%s: cert_mode must only show for tls=1, got %#v", s.NodeType, mode)
		}
	}
}
