package protocol

import (
	"encoding/json"
	"slices"
	"testing"
)

// AnyTLS 的 security=reality：握手借用真实站点，不要证书。缺省（不写 security）仍是证书 TLS，存量节点不动。

func TestAnyTLSRealityAccepted(t *testing.T) {
	cases := []struct{ name, raw string }{
		{"REALITY 不带证书", `{"security":"reality",` + parityRealitySettings() + `}`},
		{"REALITY 带 uTLS 与回落", `{"security":"reality","utls":"firefox","fallback":"decoy.example.net:80",` + parityRealitySettings() + `}`},
		{"REALITY 多个 SNI 与 short_id", `{"security":"reality",` + parityRealityMultiSettings() + `}`},
		{"存量证书 TLS 不受影响", `{"tls":true,"cert_mode":"acme"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if v, fields := Validate("anytls", 6443, json.RawMessage(tc.raw)); v != 1 || len(fields) != 0 {
				t.Fatalf("version=%d fields=%#v", v, fields)
			}
		})
	}
}

func TestAnyTLSRealityRejected(t *testing.T) {
	cases := []struct{ name, raw, field string }{
		{"REALITY 又选证书来源", `{"security":"reality","cert_mode":"acme",` + parityRealitySettings() + `}`, "protocol_config.cert_mode"},
		{"REALITY 又填证书路径", `{"security":"reality","cert_path":"` + testCertPath + `","key_path":"` + testKeyPath + `",` + parityRealitySettings() + `}`, "protocol_config.cert_path"},
		{"REALITY 又开 tls", `{"security":"reality","tls":true,` + parityRealitySettings() + `}`, "protocol_config.tls"},
		{"REALITY 缺私钥", `{"security":"reality","reality_settings":{"dest":"www.example.com:443","server_name":"www.example.com","public_key":"` + parityRealityPub + `","short_id":"0a1b2c3d"}}`, "protocol_config.reality_settings.private_key"},
		{"REALITY 缺 dest", `{"security":"reality","reality_settings":{"server_name":"www.example.com","private_key":"` + parityRealityPri + `","public_key":"` + parityRealityPub + `","short_id":"0a1b2c3d"}}`, "protocol_config.reality_settings.dest"},
		{"没选 REALITY 却填了参数", `{"tls":true,"cert_mode":"acme",` + parityRealitySettings() + `}`, "protocol_config.security"},
		{"security 乱填", `{"security":"tls","cert_mode":"acme"}`, "protocol_config.security"},
		{"证书 TLS 没证书", `{"tls":true}`, "protocol_config.cert_path"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, fields := Validate("anytls", 6443, json.RawMessage(tc.raw))
			if fields[tc.field] == "" {
				t.Fatalf("want an error on %s, got %#v", tc.field, fields)
			}
		})
	}
}

// REALITY 节点不申请证书，也不开 ECH；证书 TLS 的 AnyTLS 照旧总是用证书。
func TestAnyTLSRealityKernelShapeAndCertificate(t *testing.T) {
	kernel := KernelConfig("anytls", map[string]any{
		"security": "reality", "utls": "firefox",
		"reality_settings": map[string]any{
			"dest": "www.example.com:443", "server_name": "www.example.com",
			"private_key": parityRealityPri, "public_key": parityRealityPub, "short_id": "0a1b2c3d",
		},
	})
	if kernel["security"] != "reality" || kernel["dest"] != "www.example.com:443" || kernel["fingerprint"] != "firefox" {
		t.Fatalf("reality settings not translated: %#v", kernel)
	}
	if names, _ := kernel["server_names"].([]string); !slices.Equal(names, []string{"www.example.com"}) {
		t.Fatalf("server_names = %#v", kernel["server_names"])
	}
	if ids, _ := kernel["short_ids"].([]string); !slices.Equal(ids, []string{"0a1b2c3d"}) {
		t.Fatalf("short_ids = %#v", kernel["short_ids"])
	}
	if UsesCertificate("anytls", kernel) || CertMode("anytls", kernel) != "" {
		t.Fatalf("REALITY must not use a certificate: %#v", kernel)
	}
	if ECHUnsupportedReason("anytls", kernel) == "" {
		t.Fatal("REALITY must not offer ECH")
	}
	plain := KernelConfig("anytls", map[string]any{"tls": true, "cert_mode": "acme"})
	if !UsesCertificate("anytls", plain) || CertMode("anytls", plain) != CertModeACME {
		t.Fatalf("certificate TLS must keep using the certificate: %#v", plain)
	}
}

func TestAnyTLSRealityInSchema(t *testing.T) {
	for _, s := range Schemas() {
		if s.NodeType != "anytls" {
			continue
		}
		if !slices.Equal(s.Enums["security"], []string{"reality"}) {
			t.Errorf("security options = %v", s.Enums["security"])
		}
		for _, key := range []string{"reality_settings.dest", "reality_settings.server_name", "reality_settings.private_key", "reality_settings.public_key", "reality_settings.short_id"} {
			field := findField(s, key)
			if field == nil || len(field.ShowIf["security"]) != 1 || field.ShowIf["security"][0] != "reality" {
				t.Errorf("%s must only show for security=reality: %#v", key, field)
			}
		}
		for _, key := range []string{"cert_mode", "cert_path", "key_path", "tls"} {
			field := findField(s, key)
			if field == nil || !slices.Equal(field.ShowIf["security"], []string{""}) {
				t.Errorf("%s must be hidden under REALITY: %#v", key, field)
			}
		}
		if !slices.Contains(s.SensitiveProperties, "private_key") {
			t.Error("private_key must be sensitive")
		}
		return
	}
	t.Fatal("anytls schema missing")
}
