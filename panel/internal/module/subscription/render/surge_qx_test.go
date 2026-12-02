package render

import (
	"strings"
	"testing"
)

func TestRenderSurgeDefaultTemplate(t *testing.T) {
	n := nodeByName(t, "ss-aes128")
	body, ct, count := RenderRequest(Request{
		Format:       FormatSurge,
		Nodes:        []Node{n},
		ProxyUUID:    fixtureUUID,
		SubscribeURL: "https://sub.example.com/p/t",
	})
	s := string(body)
	if ct != "text/plain; charset=utf-8" || count != 1 {
		t.Fatalf("content-type=%q count=%d", ct, count)
	}
	for _, part := range []string{
		"#!MANAGED-CONFIG https://sub.example.com/p/t interval=43200 strict=false",
		"[General]", "[Proxy]", "[Proxy Group]", "[Rule]",
		"ss-aes128 = ss, node.example.com, 8388",
		"自动选择 = url-test, ss-aes128, url=http://www.gstatic.com/generate_204, interval=600",
		"节点选择 = select, 自动选择, ss-aes128",
		"FINAL,节点选择",
	} {
		if !strings.Contains(s, part) {
			t.Fatalf("missing %q in:\n%s", part, s)
		}
	}
	if strings.Index(s, "#!MANAGED-CONFIG") != 0 {
		t.Fatalf("托管头必须是第一行:\n%s", s)
	}
}

func TestRenderSurgeNoSubscribeURL(t *testing.T) {
	body, _, _ := RenderRequest(Request{Format: FormatSurge, Nodes: []Node{nodeByName(t, "ss-aes128")}, ProxyUUID: fixtureUUID})
	if strings.Contains(string(body), "#!MANAGED-CONFIG") {
		t.Fatalf("没有订阅链接时不该写托管头:\n%s", body)
	}
}

func TestRenderSurgeNoNodesSelectDirect(t *testing.T) {
	// vless 在 Surge 里没有对应写法，只有它一个节点时真实节点数为 0
	body, _, count := RenderRequest(Request{
		Format: FormatSurge, Nodes: []Node{nodeByName(t, "vless-grpc")}, ProxyUUID: fixtureUUID,
		InfoLines: []string{"剩余流量：1.00 GB"},
	})
	s := string(body)
	if count != 0 || !strings.Contains(s, "节点选择 = select, DIRECT") {
		t.Fatalf("count=%d\n%s", count, s)
	}
	if strings.Contains(s, "剩余流量") {
		t.Fatalf("一个真实节点都写不出时信息节点也不写:\n%s", s)
	}
}

func TestRenderSurgeInfoLinesInSelectOnly(t *testing.T) {
	body, _, _ := RenderRequest(Request{
		Format: FormatSurge, Nodes: []Node{nodeByName(t, "ss-aes128")}, ProxyUUID: fixtureUUID,
		InfoLines: []string{"剩余流量：1.00 GB", "套餐到期：2026-12-31"},
	})
	s := string(body)
	if !strings.Contains(s, "节点选择 = select, 自动选择, 剩余流量：1.00 GB, 套餐到期：2026-12-31, ss-aes128") {
		t.Fatalf("节点选择 行不对:\n%s", s)
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "自动选择 = url-test") && (strings.Contains(line, "剩余流量") || strings.Contains(line, "套餐到期")) {
			t.Fatalf("信息节点不能进自动选择: %s", line)
		}
	}
}

func TestRenderQuantumultXLines(t *testing.T) {
	nodes := []Node{nodeByName(t, "ss-aes128"), nodeByName(t, "vless-grpc"), nodeByName(t, "vmess-tcp")}
	body, ct, count := RenderRequest(Request{
		Format: FormatQuantumultX, Nodes: nodes, ProxyUUID: fixtureUUID,
		InfoLines: []string{"剩余流量：1.00 GB"},
	})
	if ct != "text/plain; charset=utf-8" || count != 2 {
		t.Fatalf("content-type=%q count=%d", ct, count)
	}
	lines := strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("应有 1 条信息节点 + 2 条真实节点，got %d:\n%s", len(lines), body)
	}
	if !strings.HasPrefix(lines[0], "shadowsocks=127.0.0.1:1, ") || !strings.HasSuffix(lines[0], "tag=剩余流量：1.00 GB") {
		t.Fatalf("第一行应是信息节点: %s", lines[0])
	}
	if !strings.HasPrefix(lines[1], "shadowsocks=node.example.com:8388,") || !strings.HasPrefix(lines[2], "vmess=node.example.com:10090,") {
		t.Fatalf("真实节点顺序不对:\n%s", body)
	}
}

func TestRenderQuantumultXAllSkippedHasNoInfoNode(t *testing.T) {
	body, _, count := RenderRequest(Request{
		Format: FormatQuantumultX, Nodes: []Node{nodeByName(t, "hy2-plain")}, ProxyUUID: fixtureUUID,
		InfoLines: []string{"剩余流量：1.00 GB"},
	})
	if count != 0 || strings.TrimSpace(string(body)) != "" {
		t.Fatalf("count=%d body=%q", count, body)
	}
}

func TestLineSafeNameInSurgeQuantumultX(t *testing.T) {
	n := Node{
		Name: "a=b,c", Type: "shadowsocks", Host: "node.example.com", Port: 8388,
		Config: map[string]any{"method": "aes-128-gcm"},
	}
	surge, _, _ := RenderRequest(Request{Format: FormatSurge, Nodes: []Node{n}, ProxyUUID: fixtureUUID})
	if !strings.Contains(string(surge), "\na b c = ss, node.example.com, 8388,") {
		t.Fatalf("surge name:\n%s", surge)
	}
	qx, _, _ := RenderRequest(Request{Format: FormatQuantumultX, Nodes: []Node{n}, ProxyUUID: fixtureUUID})
	if !strings.HasSuffix(strings.TrimSpace(string(qx)), "tag=a b c") {
		t.Fatalf("quantumult x name: %s", qx)
	}
}

// 路径、Host、SNI 里的逗号会把一行切成两段字段，这样的节点整个跳过，别的节点照常。
func TestSurgeQuantumultXSkipFieldSeparator(t *testing.T) {
	good := nodeByName(t, "ss-aes128")
	bad := Node{
		Name: "comma-path", Type: "vmess", Host: "node.example.com", Port: 443,
		Config: map[string]any{"network": "ws", "ws_path": "/a,b", "host": "cdn.example.com"},
	}
	for _, f := range []Format{FormatSurge, FormatQuantumultX} {
		body, _, count := RenderRequest(Request{Format: f, Nodes: []Node{bad, good}, ProxyUUID: fixtureUUID})
		if count != 1 {
			t.Fatalf("%s: 应只渲染 1 个真实节点，count=%d", f, count)
		}
		if strings.Contains(string(body), "/a,b") {
			t.Fatalf("%s: 含逗号的路径不该写进去:\n%s", f, body)
		}
	}
	if line, reason := nodeToSurge(bad, fixtureUUID); line != "" || !strings.Contains(reason, "逗号") {
		t.Fatalf("surge: line=%q reason=%q", line, reason)
	}
	if line, reason := nodeToQuantumultX(bad, fixtureUUID); line != "" || !strings.Contains(reason, "逗号") {
		t.Fatalf("quantumult x: line=%q reason=%q", line, reason)
	}
}

func TestSurgeQuantumultXSkipNewlineField(t *testing.T) {
	bad := nodeByName(t, "hy2-plain")
	bad.Config = map[string]any{"server_name": "sni.example.com\nfoo = bar"}
	tuic := nodeByName(t, "tuic")
	tuic.Config = map[string]any{"server_name": "sni.example.com\nfoo = bar"}
	if line, reason := nodeToSurge(bad, fixtureUUID); line != "" || reason == "" {
		t.Fatalf("surge hysteria2: line=%q reason=%q", line, reason)
	}
	if line, reason := nodeToSurge(tuic, fixtureUUID); line != "" || reason == "" {
		t.Fatalf("surge tuic: line=%q reason=%q", line, reason)
	}
	sock := Node{Name: "s", Type: "socks", Host: "node.example.com", Port: 1, Config: map[string]any{"tls": true, "server_name": "a\nb"}}
	if line, reason := nodeToQuantumultX(sock, fixtureUUID); line != "" || reason == "" {
		t.Fatalf("quantumult x socks: line=%q reason=%q", line, reason)
	}
}

// 普通 TLS 的 VMess / Trojan / VLESS：两种格式都要带上 TLS、SNI 与跳过校验。
func TestSurgeQuantumultXPlainTLS(t *testing.T) {
	tlsCfg := func(extra map[string]any) map[string]any {
		cfg := map[string]any{"network": "tcp", "tls": true, "server_name": "edge.example.com", "allow_insecure": true}
		for k, v := range extra {
			cfg[k] = v
		}
		return cfg
	}
	vmess := Node{Name: "vm", Type: "vmess", Host: "203.0.113.9", Port: 443, Config: tlsCfg(nil)}
	vless := Node{Name: "vl", Type: "vless", Host: "203.0.113.9", Port: 443, Config: tlsCfg(map[string]any{"flow": "xtls-rprx-vision"})}
	vmessWS := Node{Name: "vw", Type: "vmess", Host: "203.0.113.9", Port: 443, Config: tlsCfg(map[string]any{"network": "ws", "ws_path": "/ws", "host": "cdn.example.com"})}

	surgeVmess, _ := nodeToSurge(vmess, fixtureUUID)
	for _, want := range []string{"= vmess, 203.0.113.9, 443", "tls=true", "sni=edge.example.com", "skip-cert-verify=true"} {
		if !strings.Contains(surgeVmess, want) {
			t.Errorf("surge vmess tls lacks %q: %s", want, surgeVmess)
		}
	}
	surgeWS, _ := nodeToSurge(vmessWS, fixtureUUID)
	for _, want := range []string{"ws=true", "ws-path=/ws", "ws-headers=Host:cdn.example.com", "tls=true", "sni=edge.example.com"} {
		if !strings.Contains(surgeWS, want) {
			t.Errorf("surge vmess ws+tls lacks %q: %s", want, surgeWS)
		}
	}
	surgeVless, _ := nodeToSurge(vless, fixtureUUID)
	for _, want := range []string{"= vless, 203.0.113.9, 443", "username=" + fixtureUUID, "flow=xtls-rprx-vision", "tls=true", "sni=edge.example.com", "skip-cert-verify=true"} {
		if !strings.Contains(surgeVless, want) {
			t.Errorf("surge vless tls lacks %q: %s", want, surgeVless)
		}
	}
	if strings.Contains(surgeVless, "reality") {
		t.Errorf("plain TLS must not render REALITY parameters: %s", surgeVless)
	}

	qxVmess, _ := nodeToQuantumultX(vmess, fixtureUUID)
	for _, want := range []string{"vmess=203.0.113.9:443", "obfs=over-tls", "tls-verification=false", "tls-host=edge.example.com"} {
		if !strings.Contains(qxVmess, want) {
			t.Errorf("qx vmess tls lacks %q: %s", want, qxVmess)
		}
	}
	qxWS, _ := nodeToQuantumultX(vmessWS, fixtureUUID)
	for _, want := range []string{"obfs=wss", "obfs-host=cdn.example.com", "obfs-uri=/ws", "tls-host=edge.example.com"} {
		if !strings.Contains(qxWS, want) {
			t.Errorf("qx vmess wss lacks %q: %s", want, qxWS)
		}
	}
	qxVless, _ := nodeToQuantumultX(vless, fixtureUUID)
	for _, want := range []string{"vless=203.0.113.9:443", "method=none", "obfs=over-tls", "tls-verification=false",
		"tls-host=edge.example.com", "vless-flow=xtls-rprx-vision"} {
		if !strings.Contains(qxVless, want) {
			t.Errorf("qx vless tls lacks %q: %s", want, qxVless)
		}
	}
	if strings.Contains(qxVless, "reality") {
		t.Errorf("plain TLS must not render REALITY parameters: %s", qxVless)
	}
}

func TestSurgeQuantumultXIPv6Host(t *testing.T) {
	n := Node{Name: "v6", Type: "shadowsocks", Host: "2001:db8::1", Port: 8388, Config: map[string]any{"method": "aes-128-gcm"}}
	qx, _ := nodeToQuantumultX(n, fixtureUUID)
	if !strings.HasPrefix(qx, "shadowsocks=[2001:db8::1]:8388, ") {
		t.Fatalf("IPv6 地址要加方括号: %s", qx)
	}
}

func TestRenderExpiredSurgeQuantumultX(t *testing.T) {
	const notice = "已于 2026-10-07 14:32 到期，续费后更新订阅即可恢复"
	surge, ct := RenderExpired(FormatSurge, notice)
	s := string(surge)
	if ct != "text/plain; charset=utf-8" {
		t.Fatalf("surge content-type: %s", ct)
	}
	for _, want := range []string{"[Proxy]", notice + " = ss, 127.0.0.1, 1,", "[Proxy Group]", "节点选择 = select, " + notice, "[Rule]", "FINAL,节点选择"} {
		if !strings.Contains(s, want) {
			t.Fatalf("surge expired lacks %q:\n%s", want, s)
		}
	}
	qx, ct := RenderExpired(FormatQuantumultX, notice)
	if ct != "text/plain; charset=utf-8" {
		t.Fatalf("quantumult x content-type: %s", ct)
	}
	want := "shadowsocks=127.0.0.1:1, method=aes-128-gcm, password=expired, fast-open=false, udp-relay=false, tag=" + notice + "\n"
	if string(qx) != want {
		t.Fatalf("quantumult x expired\n  got:  %q\n  want: %q", qx, want)
	}
}
