package protocol

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const cfDNS = `"cert_challenge":"dns","dns_provider":"cloudflare","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"tok"}`

func TestValidateDNSChallengeAccepted(t *testing.T) {
	cases := []struct{ nodeType, raw string }{
		{"hysteria2", `{"cert_mode":"acme",` + cfDNS + `}`},
		{"tuic", `{"cert_mode":"acme","network":"udp",` + cfDNS + `}`},
		{"juicity", `{"cert_mode":"acme",` + cfDNS + `}`},
		{"anytls", `{"cert_mode":"acme","tls":true,` + cfDNS + `}`},
		{"naive", `{"cert_mode":"acme","tls":true,` + cfDNS + `}`},
		{"trojan", `{"tls":1,"cert_mode":"acme",` + cfDNS + `}`},
		{"socks", `{"tls":true,"cert_mode":"acme",` + cfDNS + `}`},
		{"http", `{"tls":true,"cert_mode":"acme",` + cfDNS + `}`},
		// 显式选 http 等于缺省
		{"hysteria2", `{"cert_mode":"acme","cert_challenge":"http"}`},
	}
	for _, tc := range cases {
		t.Run(tc.nodeType, func(t *testing.T) {
			if v, fields := Validate(tc.nodeType, 443, json.RawMessage(tc.raw)); v != 1 || len(fields) != 0 {
				t.Fatalf("version=%d fields=%#v", v, fields)
			}
		})
	}
}

func TestValidateDNSChallengeRejected(t *testing.T) {
	cases := []struct {
		name, nodeType, raw, field string
	}{
		{"没选托管商", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"t"}}`, "protocol_config.dns_provider"},
		{"托管商不认识", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"nope","dns_env":{"X":"y"}}`, "protocol_config.dns_provider"},
		{"没带凭据", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"cloudflare"}`, "protocol_config.dns_env"},
		{"凭据缺变量", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"alidns","dns_env":{"ALICLOUD_ACCESS_KEY":"a"}}`, "protocol_config.dns_env"},
		{"凭据值为空", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"cloudflare","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"  "}}`, "protocol_config.dns_env"},
		{"变量名小写", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"cloudflare","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"t","path":"x"}}`, "protocol_config.dns_env"},
		{"改进程变量", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"cloudflare","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"t","LD_PRELOAD":"x"}}`, "protocol_config.dns_env"},
		{"代理变量", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"cloudflare","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"t","HTTPS_PROXY":"x"}}`, "protocol_config.dns_env"},
		{"值不是字符串", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"cloudflare","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":1}}`, "protocol_config.dns_env"},
		{"值太长", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"cloudflare","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"` + strings.Repeat("a", maxDNSEnvValue+1) + `"}}`, "protocol_config.dns_env"},
		{"凭据不是对象", "hysteria2", `{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"cloudflare","dns_env":"tok"}`, "protocol_config.dns_env"},
		{"验证方式不认识", "hysteria2", `{"cert_mode":"acme","cert_challenge":"tls-alpn"}`, "protocol_config.cert_challenge"},
		{"验证方式不是字符串", "hysteria2", `{"cert_mode":"acme","cert_challenge":1}`, "protocol_config.cert_challenge"},
		{"手填证书不能带验证方式", "hysteria2", `{"cert_mode":"file","cert_path":"` + testCertPath + `","key_path":"` + testKeyPath + `",` + cfDNS + `}`, "protocol_config.cert_challenge"},
		{"缺省证书来源按手填，也不能带", "hysteria2", `{"cert_path":"` + testCertPath + `","key_path":"` + testKeyPath + `",` + cfDNS + `}`, "protocol_config.cert_challenge"},
		{"HTTP-01 不许带托管商", "hysteria2", `{"cert_mode":"acme","cert_challenge":"http","dns_provider":"cloudflare"}`, "protocol_config.dns_provider"},
		{"缺省验证方式也不许带凭据", "hysteria2", `{"cert_mode":"acme","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"t"}}`, "protocol_config.dns_provider"},
		{"vless 不加密没有证书来源", "vless", `{"network":"ws","tls":0,` + cfDNS + `}`, "protocol_config.cert_challenge"},
		{"shadowsocks 没有证书", "shadowsocks", `{"cipher":"aes-128-gcm",` + cfDNS + `}`, "protocol_config.cert_challenge"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, fields := Validate(tc.nodeType, 443, json.RawMessage(tc.raw))
			if fields[tc.field] == "" {
				t.Fatalf("want error on %s, got %#v", tc.field, fields)
			}
			for key, msg := range fields {
				if strings.Contains(msg, "tok") && tc.name != "凭据不是对象" {
					t.Fatalf("error on %s echoes the credential: %q", key, msg)
				}
			}
		})
	}
}

func TestDNSCredentialSchemes(t *testing.T) {
	schemes := DNSProviders["alidns"]
	if ok, _ := dnsCredentialsComplete("alidns", schemes, map[string]any{"ALICLOUD_ACCESS_KEY": "a", "ALICLOUD_SECRET_KEY": "b"}); !ok {
		t.Fatal("AccessKey scheme should satisfy alidns")
	}
	if ok, _ := dnsCredentialsComplete("alidns", schemes, map[string]any{"ALICLOUD_RAM_ROLE": "r"}); !ok {
		t.Fatal("RAM role scheme should satisfy alidns")
	}
	if ok, msg := dnsCredentialsComplete("alidns", schemes, map[string]any{"ALICLOUD_ACCESS_KEY": "a"}); ok || !strings.Contains(msg, "ALICLOUD_RAM_ROLE") {
		t.Fatalf("partial alidns should list every scheme, got ok=%v msg=%q", ok, msg)
	}
	if ok, msg := dnsCredentialsComplete("cloudflare", DNSProviders["cloudflare"], map[string]any{"CLOUDFLARE_EMAIL": "e"}); ok || msg == "" {
		t.Fatalf("partial cloudflare global-key scheme should fail with a message, got ok=%v msg=%q", ok, msg)
	}
	if ok, msg := dnsCredentialsComplete("duckdns", DNSProviders["duckdns"], map[string]any{}); ok || !strings.Contains(msg, "DUCKDNS_TOKEN") {
		t.Fatalf("single-scheme provider should name the missing variable, got ok=%v msg=%q", ok, msg)
	}
}

func TestValidateCertIdentityDNS(t *testing.T) {
	raw := func(sni string) json.RawMessage {
		return json.RawMessage(`{"cert_mode":"acme","tls_settings":{"server_name":"` + sni + `"},` + cfDNS + `}`)
	}
	if f := ValidateCertIdentity("hysteria2", "192.0.2.1", raw("node1.example.com")); len(f) != 0 {
		t.Fatalf("domain should pass DNS-01: %#v", f)
	}
	f := ValidateCertIdentity("hysteria2", "192.0.2.1", raw("203.0.113.9"))
	if f["protocol_config.tls_settings.server_name"] == "" {
		t.Fatalf("an IP certificate name must be rejected for DNS-01, got %#v", f)
	}
	f = ValidateCertIdentity("hysteria2", "203.0.113.9", json.RawMessage(`{"cert_mode":"acme",`+cfDNS+`}`))
	if f["server_host"] == "" {
		t.Fatalf("an IP host without SNI must be rejected for DNS-01, got %#v", f)
	}
	// HTTP-01 仍然可以给公网 IP 申请
	if f := ValidateCertIdentity("hysteria2", "203.0.113.9", json.RawMessage(`{"cert_mode":"acme"}`)); len(f) != 0 {
		t.Fatalf("HTTP-01 on a public IP must stay valid: %#v", f)
	}
}

func TestRedactDropsDNSEnv(t *testing.T) {
	out := string(redact(json.RawMessage(`{"cert_mode":"acme",` + cfDNS + `}`)))
	if strings.Contains(out, "tok") || strings.Contains(out, "dns_env") || strings.Contains(out, "CLOUDFLARE_DNS_API_TOKEN") {
		t.Fatalf("redact leaked DNS credentials: %s", out)
	}
	if !strings.Contains(out, `"dns_provider":"cloudflare"`) || !strings.Contains(out, `"cert_challenge":"dns"`) {
		t.Fatalf("redact should keep the non-secret DNS fields: %s", out)
	}
}

func TestDNSChallengeSchemaWiring(t *testing.T) {
	certProtocols := map[string]bool{}
	for _, name := range []string{"hysteria2", "hy3", "fraw", "tuic", "juicity", "anytls", "naive", "trojan", "socks", "http", "vless", "vmess"} {
		certProtocols[name] = true
	}
	for _, s := range Schemas() {
		has := slices.Contains(s.AllowedProperties, "dns_env")
		if has != certProtocols[s.NodeType] {
			t.Errorf("%s: dns_env in schema = %v, want %v", s.NodeType, has, certProtocols[s.NodeType])
			continue
		}
		if !has {
			continue
		}
		for _, key := range []string{"cert_challenge", "dns_provider", "dns_env"} {
			if !slices.Contains(s.AllowedProperties, key) {
				t.Errorf("%s: %s missing from allowed_properties", s.NodeType, key)
			}
			if s.Hints[key] == "" {
				t.Errorf("%s: %s has no hint", s.NodeType, key)
			}
		}
		if !slices.Contains(s.SensitiveProperties, "dns_env") {
			t.Errorf("%s: dns_env must be sensitive", s.NodeType)
		}
		if s.PropertyTypes["dns_env"] != "json" {
			t.Errorf("%s: dns_env type %q, want json", s.NodeType, s.PropertyTypes["dns_env"])
		}
		if !slices.Equal(s.Enums["dns_provider"], DNSProviderNames()) {
			t.Errorf("%s: dns_provider options %v do not match the registry %v", s.NodeType, s.Enums["dns_provider"], DNSProviderNames())
		}
		if !slices.Equal(s.Enums["cert_challenge"], []string{CertChallengeHTTP, CertChallengeDNS}) {
			t.Errorf("%s: cert_challenge options %v", s.NodeType, s.Enums["cert_challenge"])
		}
	}
}

func TestDNSChallengeFormVisibility(t *testing.T) {
	for _, s := range Schemas() {
		if !slices.Contains(s.AllowedProperties, "dns_env") {
			continue
		}
		challenge := findField(s, "cert_challenge")
		env := findField(s, "dns_env")
		provider := findField(s, "dns_provider")
		if challenge == nil || env == nil || provider == nil {
			t.Fatalf("%s: form lacks a DNS-01 field", s.NodeType)
		}
		for _, f := range []*FormField{challenge, provider, env} {
			if !slices.Equal(f.ShowIf["cert_mode"], []string{"acme"}) {
				t.Errorf("%s: %s must only show for cert_mode=acme, got %#v", s.NodeType, f.Path, f.ShowIf)
			}
		}
		for _, f := range []*FormField{provider, env} {
			if !slices.Equal(f.ShowIf["cert_challenge"], []string{"dns"}) {
				t.Errorf("%s: %s must only show for cert_challenge=dns, got %#v", s.NodeType, f.Path, f.ShowIf)
			}
		}
	}
}

func TestDNSProviderLabelsCoverRegistry(t *testing.T) {
	labels := dnsProviderLabels()
	for _, name := range DNSProviderNames() {
		if labels[name] == "" {
			t.Errorf("provider %s has no label", name)
		}
	}
	if labels[""] == "" {
		t.Error("the empty option needs a prompt label, otherwise the select reads 默认")
	}
	if len(labels) != len(DNSProviders)+1 {
		t.Errorf("labels %d != registry %d + the empty option", len(labels), len(DNSProviders))
	}
}
