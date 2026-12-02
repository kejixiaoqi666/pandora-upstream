package render

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

// VLESS / VMess 的普通 TLS（tls=true、没有 REALITY）：订阅三种主格式都要带上 TLS、SNI 与跳过校验。
func TestStreamPlainTLSRendersInAllFormats(t *testing.T) {
	for _, nodeType := range []string{"vless", "vmess"} {
		t.Run(nodeType, func(t *testing.T) {
			cfg := map[string]any{"network": "tcp", "tls": true, "server_name": "edge.example.com", "allow_insecure": true}
			if nodeType == "vless" {
				cfg["flow"] = "xtls-rprx-vision"
			} else {
				cfg["security"] = "auto"
			}
			node := Node{Name: "edge-" + nodeType, Type: nodeType, Host: "203.0.113.9", Port: 443, Config: cfg}

			clash, _, count := renderPlain(FormatClash, []Node{node}, fixtureUUID, "", Options{})
			if count != 1 {
				t.Fatalf("clash count=%d body=%s", count, clash)
			}
			body := string(clash)
			for _, want := range []string{"tls: true", `servername: "edge.example.com"`, "skip-cert-verify: true"} {
				if !strings.Contains(body, want) {
					t.Fatalf("clash %s lacks %q:\n%s", nodeType, want, body)
				}
			}
			if strings.Contains(body, "reality-opts") {
				t.Fatalf("plain TLS must not render REALITY options:\n%s", body)
			}
			if nodeType == "vless" && !strings.Contains(body, "xtls-rprx-vision") {
				t.Fatalf("clash vless over tcp + TLS keeps the Vision flow:\n%s", body)
			}

			singbox, _, count := renderPlain(FormatSingbox, []Node{node}, fixtureUUID, "", Options{})
			if count != 1 {
				t.Fatalf("sing-box count=%d", count)
			}
			var decoded struct {
				Outbounds []map[string]any `json:"outbounds"`
			}
			if err := json.Unmarshal(singbox, &decoded); err != nil {
				t.Fatal(err)
			}
			var tlsOut map[string]any
			for _, o := range decoded.Outbounds {
				if o["tag"] == node.Name {
					tlsOut, _ = o["tls"].(map[string]any)
				}
			}
			if tlsOut == nil || tlsOut["enabled"] != true || tlsOut["server_name"] != "edge.example.com" || tlsOut["insecure"] != true {
				t.Fatalf("sing-box %s tls block = %#v", nodeType, tlsOut)
			}
			if _, reality := tlsOut["reality"]; reality {
				t.Fatalf("plain TLS must not render a reality block: %#v", tlsOut)
			}

			uriBody, _, count := renderPlain(FormatURI, []Node{node}, fixtureUUID, "", Options{})
			if count != 1 {
				t.Fatalf("URI count=%d", count)
			}
			plain, err := base64.StdEncoding.DecodeString(string(uriBody))
			if err != nil {
				t.Fatal(err)
			}
			link := string(plain)
			if nodeType == "vless" {
				for _, want := range []string{"security=tls", "sni=edge.example.com", "allowInsecure=1"} {
					if !strings.Contains(link, want) {
						t.Fatalf("vless link lacks %q: %s", want, link)
					}
				}
			} else {
				payload := strings.TrimPrefix(strings.TrimSpace(link), "vmess://")
				raw, err := base64.StdEncoding.DecodeString(payload)
				if err != nil {
					t.Fatalf("vmess link payload: %v (%s)", err, link)
				}
				var obj map[string]any
				if err := json.Unmarshal(raw, &obj); err != nil {
					t.Fatal(err)
				}
				if obj["tls"] != "tls" || obj["sni"] != "edge.example.com" {
					t.Fatalf("vmess link fields: %#v", obj)
				}
			}
		})
	}
}
