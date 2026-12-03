package render

import "testing"

func TestSelfCertPinClash(t *testing.T) {
	fp := "ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12ab12"
	n := Node{Name: "hk", Type: "hysteria2", Host: "1.2.3.4", Port: 443,
		Config: map[string]any{"cert_mode": "self", "cert_fingerprint": fp}}
	p, reason := nodeToClash(n, "uuid", false)
	if reason != "" {
		t.Fatal(reason)
	}
	if p["fingerprint"] != fp || p["skip-cert-verify"] != true {
		t.Fatalf("自签应带指纹并允许不钉扎的客户端跳过校验: %v", p)
	}
	n.Config = map[string]any{"cert_mode": "acme", "cert_fingerprint": fp}
	if p, _ := nodeToClash(n, "uuid", false); p["fingerprint"] != nil {
		t.Fatalf("非 self 不该带指纹: %v", p)
	}
}
