package core

import "testing"

func TestInboundCertWantDefaultsToHTTP(t *testing.T) {
	want := InboundCertWant(map[string]any{"cert_mode": "acme", "cert_identifier": " Node1.Example.com. "})
	if want.Identifier != "node1.example.com" || want.DNS != nil {
		t.Fatalf("%+v", want)
	}
	// 写了 dns_provider 但没选 dns 验证：照样走 HTTP-01，不读这些字段
	want = InboundCertWant(map[string]any{"cert_mode": "acme", "cert_identifier": "a.example.com", "cert_challenge": "http", "dns_provider": "cloudflare"})
	if want.DNS != nil {
		t.Fatalf("cert_challenge=http 不该带 DNS 配置: %+v", want.DNS)
	}
}

func TestInboundCertWantDNS(t *testing.T) {
	want := InboundCertWant(map[string]any{
		"cert_mode": "acme", "cert_identifier": "a.example.com", "cert_challenge": " DNS ",
		"dns_provider": " CloudFlare ",
		"dns_env":      map[string]any{"CLOUDFLARE_DNS_API_TOKEN": "tok", "BAD": 12, "ALSO_BAD": nil},
	})
	if want.DNS == nil || want.DNS.Provider != "cloudflare" {
		t.Fatalf("%+v", want.DNS)
	}
	// 只收字符串值，别的类型（数字、null）忽略
	if len(want.DNS.Env) != 1 || want.DNS.Env["CLOUDFLARE_DNS_API_TOKEN"] != "tok" {
		t.Fatalf("env = %v", want.DNS.Env)
	}
}

func TestInboundCertWantDNSWithoutEnv(t *testing.T) {
	want := InboundCertWant(map[string]any{"cert_mode": "acme", "cert_identifier": "a.example.com", "cert_challenge": "dns"})
	if want.DNS == nil || want.DNS.Provider != "" || want.DNS.Env == nil || len(want.DNS.Env) != 0 {
		t.Fatalf("缺托管商和凭据时仍要带上空的 DNS 配置，让申请时报 dns_config_invalid，而不是悄悄退回 HTTP-01: %+v", want.DNS)
	}
}
