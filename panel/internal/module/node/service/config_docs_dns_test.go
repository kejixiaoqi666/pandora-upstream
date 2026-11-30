package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const dnsCredsJSON = `"cert_challenge":"dns","dns_provider":"cloudflare","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"tok"}`

func dnsDoc(t *testing.T, nodeType, host, proto string) (map[string]any, error) {
	t.Helper()
	doc, err := buildNodeConfigDoc(uuid.New(), nodeType, 443, host, proto, nil, nil, nil, nil)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(doc.JSON, &m); err != nil {
		t.Fatal(err)
	}
	return m, nil
}

// VLESS / VMess 的普通 TLS 走与 Trojan 同一条证书路径：自动申请时文档带 cert_identifier，REALITY 与不加密都不带。
func TestBuildNodeConfigDocStreamPlainTLSCertificate(t *testing.T) {
	for _, nodeType := range []string{"vless", "vmess"} {
		m, err := dnsDoc(t, nodeType, "Node1.Example.com", `{"network":"tcp","tls":1,"cert_mode":"acme"}`)
		if err != nil {
			t.Fatalf("%s: %v", nodeType, err)
		}
		if m["tls"] != true || m["cert_mode"] != "acme" || m["cert_identifier"] != "node1.example.com" {
			t.Fatalf("%s: plain TLS + acme doc = %v", nodeType, m)
		}
		if _, ok := m["cert_path"]; ok {
			t.Fatalf("%s: acme doc must not carry cert_path: %v", nodeType, m)
		}
		if _, err := dnsDoc(t, nodeType, "10.0.0.1", `{"network":"tcp","tls":1,"cert_mode":"acme"}`); err == nil {
			t.Fatalf("%s: a private address cannot get an ACME certificate", nodeType)
		}
		off, err := dnsDoc(t, nodeType, "Node1.Example.com", `{"network":"ws","tls":0}`)
		if err != nil {
			t.Fatalf("%s: %v", nodeType, err)
		}
		if _, ok := off["cert_identifier"]; ok {
			t.Fatalf("%s: no TLS, no certificate identity: %v", nodeType, off)
		}
	}
	file, err := dnsDoc(t, "vless", "node1.example.com", `{"network":"tcp","tls":1,"cert_mode":"file","cert_path":"/etc/pandora-native/certs/a/fullchain.pem","key_path":"/etc/pandora-native/certs/a/privkey.pem"}`)
	if err != nil {
		t.Fatal(err)
	}
	if file["tls"] != true || file["cert_path"] == nil {
		t.Fatalf("file mode keeps the paths: %v", file)
	}
	if _, ok := file["cert_identifier"]; ok {
		t.Fatalf("file mode has no identifier: %v", file)
	}
}

func TestBuildNodeConfigDocDNSChallenge(t *testing.T) {
	t.Run("acme 加 dns 带着托管商与凭据下发", func(t *testing.T) {
		m, err := dnsDoc(t, "hysteria2", "node1.example.com", `{"cert_mode":"acme",`+dnsCredsJSON+`}`)
		if err != nil {
			t.Fatal(err)
		}
		if m["cert_challenge"] != "dns" || m["dns_provider"] != "cloudflare" {
			t.Fatalf("challenge/provider missing: %v", m)
		}
		env, _ := m["dns_env"].(map[string]any)
		if env["CLOUDFLARE_DNS_API_TOKEN"] != "tok" {
			t.Fatalf("dns_env missing: %v", m["dns_env"])
		}
		if m["cert_identifier"] != "node1.example.com" {
			t.Fatalf("cert_identifier %v", m["cert_identifier"])
		}
	})

	t.Run("acme 选 http 时三个键都不下发", func(t *testing.T) {
		m, err := dnsDoc(t, "hysteria2", "node1.example.com", `{"cert_mode":"acme","cert_challenge":"http"}`)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"cert_challenge", "dns_provider", "dns_env"} {
			if _, ok := m[key]; ok {
				t.Fatalf("%s must not be delivered for HTTP-01: %v", key, m[key])
			}
		}
	})

	t.Run("历史数据里残留的凭据在 http 下也不下发", func(t *testing.T) {
		m, err := dnsDoc(t, "hysteria2", "node1.example.com", `{"cert_mode":"acme","cert_challenge":"http","dns_provider":"cloudflare","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"tok"}}`)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := m["dns_env"]; ok {
			t.Fatalf("stale credentials leaked into an HTTP-01 doc: %v", m)
		}
	})

	t.Run("手填证书时凭据不下发", func(t *testing.T) {
		proto := `{"cert_mode":"file","cert_path":"/etc/pandora-native/certs/a/fullchain.pem","key_path":"/etc/pandora-native/certs/a/privkey.pem",` + dnsCredsJSON + `}`
		m, err := dnsDoc(t, "hysteria2", "node1.example.com", proto)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"cert_challenge", "dns_provider", "dns_env"} {
			if _, ok := m[key]; ok {
				t.Fatalf("%s must not be delivered in file mode: %v", key, m[key])
			}
		}
	})

	t.Run("dns 不能给 IP 申请", func(t *testing.T) {
		_, err := dnsDoc(t, "hysteria2", "203.0.113.9", `{"cert_mode":"acme",`+dnsCredsJSON+`}`)
		if err == nil || !strings.Contains(err.Error(), "DNS-01") {
			t.Fatalf("want a DNS-01 IP error, got %v", err)
		}
	})

	t.Run("dns 的文档摘要随凭据变化", func(t *testing.T) {
		build := func(token string) string {
			doc, err := buildNodeConfigDoc(uuid.New(), "hysteria2", 443, "node1.example.com",
				`{"cert_mode":"acme","cert_challenge":"dns","dns_provider":"cloudflare","dns_env":{"CLOUDFLARE_DNS_API_TOKEN":"`+token+`"}}`, nil, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			return doc.SHA256
		}
		if build("a") == build("b") {
			t.Fatal("rotating the DNS credential must change the config digest so the node reloads it")
		}
	})
}
