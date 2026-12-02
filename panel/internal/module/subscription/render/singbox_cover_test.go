package render

import (
	"encoding/json"
	"strings"
	"testing"
)

const (
	sbUAOfficial = "SFA/1.14.2 (614; sing-box 1.14.2; language zh_CN)"
	sbDoH        = "https://panel.example.com:8443/pfx/tok0123456789abcdef/dns-query"
)

func sbCoverNodes() []Node {
	return append(coverFixtureNodes(), Node{
		Name: "芬兰 01", Type: "shadowtls", Host: "203.0.113.10", Port: 9443,
		Config: map[string]any{"password": "x", "method": "aes-128-gcm", "handshake": "www.example.com"},
	})
}

func sbRender(t *testing.T, ua, doh string, covers map[string]string) (map[string]any, string) {
	t.Helper()
	body, _, _ := RenderRequest(Request{
		Format: FormatSingbox, UA: ua, Nodes: sbCoverNodes(), ProxyUUID: fixtureUUID,
		Covers: covers, DoHURL: doh,
	})
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("不是合法 JSON: %v\n%s", err, body)
	}
	return m, string(body)
}

func sbOutbound(t *testing.T, m map[string]any, tag string) map[string]any {
	t.Helper()
	for _, o := range m["outbounds"].([]any) {
		if om := o.(map[string]any); om["tag"] == tag {
			return om
		}
	}
	t.Fatalf("没有出站 %q", tag)
	return nil
}

func TestSingboxCoverHost(t *testing.T) {
	m, body := sbRender(t, sbUAOfficial, sbDoH, map[string]string{"203.0.113.10": "cdn.example.org"})
	if strings.Contains(body, "203.0.113.10") {
		t.Fatalf("订阅里不该出现真实入口 IP:\n%s", body)
	}
	resolver := map[string]any{"server": "dns-cover", "strategy": "ipv4_only"}
	for _, tag := range []string{"香港 01", "香港 02"} {
		o := sbOutbound(t, m, tag)
		if o["server"] != "cdn.example.org" || !equalJSON(o["domain_resolver"], resolver) {
			t.Fatalf("%s: %+v", tag, o)
		}
	}
	if o := sbOutbound(t, m, "日本 01"); o["server"] != "jp.example.net" || o["domain_resolver"] != nil {
		t.Fatalf("没配伪装域名的节点保持原样: %+v", o)
	}
	// ShadowTLS：domain_resolver 写在真正去连服务器的外层出站上，内层 Shadowsocks 不写
	if o := sbOutbound(t, m, "芬兰 01"); o["server"] != "cdn.example.org" || o["domain_resolver"] != nil || o["detour"] == nil {
		t.Fatalf("内层 shadowsocks: %+v", o)
	}
	outer := sbOutbound(t, m, "芬兰 01 · shadowtls")
	if outer["server"] != "cdn.example.org" || !equalJSON(outer["domain_resolver"], resolver) {
		t.Fatalf("外层 shadowtls: %+v", outer)
	}
	// dns.servers 多一个私有 DoH：主机、端口、路径取自订阅专属的 DoH 地址
	var found map[string]any
	for _, s := range m["dns"].(map[string]any)["servers"].([]any) {
		if sm := s.(map[string]any); sm["tag"] == "dns-cover" {
			found = sm
		}
	}
	want := map[string]any{"type": "https", "tag": "dns-cover", "server": "panel.example.com", "server_port": float64(8443), "path": "/pfx/tok0123456789abcdef/dns-query", "domain_resolver": "dns-direct"}
	if !equalJSON(found, want) {
		t.Fatalf("dns-cover = %+v", found)
	}
}

func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

// DoH 服务器写的是 IP 时不需要 domain_resolver
func TestSingboxCoverDoHByIP(t *testing.T) {
	m, _ := sbRender(t, sbUAOfficial, "https://192.0.2.9/pfx/tok0123456789abcdef/dns-query", map[string]string{"203.0.113.10": "cdn.example.org"})
	for _, s := range m["dns"].(map[string]any)["servers"].([]any) {
		if sm := s.(map[string]any); sm["tag"] == "dns-cover" && sm["domain_resolver"] != nil {
			t.Fatalf("IP 形式的 DoH 服务器不该带 domain_resolver: %+v", sm)
		}
	}
}

func TestSingboxCoverDefaultPort(t *testing.T) {
	m, _ := sbRender(t, sbUAOfficial, "https://panel.example.com/pfx/tok0123456789abcdef/dns-query", map[string]string{"203.0.113.10": "cdn.example.org"})
	for _, s := range m["dns"].(map[string]any)["servers"].([]any) {
		if sm := s.(map[string]any); sm["tag"] == "dns-cover" && sm["server_port"] != float64(443) {
			t.Fatalf("缺省端口应是 443: %+v", sm)
		}
	}
}

// 认不出内核版本、版本低于 1.12、或 DoH 地址不是 https：一律保持真实地址，输出与不带伪装域名时逐字节相同。
func TestSingboxCoverNeedsOfficialCore(t *testing.T) {
	covers := map[string]string{"203.0.113.10": "cdn.example.org"}
	for name, c := range map[string]struct{ ua, doh string }{
		"Hiddify 认不出版本": {"HiddifyNext/2.5.7 (windows)", sbDoH},
		"Karing":        {"Karing/1.2.3", sbDoH},
		"空 UA":          {"", sbDoH},
		"内核 1.11":       {"SFA/1.11.9 (500; sing-box 1.11.9; language zh_CN)", sbDoH},
		"DoH 不是 https":  {sbUAOfficial, "http://panel.example.com/pfx/tok0123456789abcdef/dns-query"},
		"DoH 地址坏了":      {sbUAOfficial, "://bad"},
		"没有 DoH 地址":     {sbUAOfficial, ""},
	} {
		_, got := sbRender(t, c.ua, c.doh, covers)
		_, plain := sbRender(t, c.ua, "", nil)
		if got != plain {
			t.Errorf("%s：应与不带伪装域名时逐字节相同", name)
		}
	}
	// 1.12 起可以
	if _, got := sbRender(t, "SFA/1.12.0 (1; sing-box 1.12.0; language zh_CN)", sbDoH, covers); !strings.Contains(got, "cdn.example.org") {
		t.Error("1.12 应该用伪装域名")
	}
}

func TestSingboxCoverNotListedWhenUnused(t *testing.T) {
	_, body := sbRender(t, sbUAOfficial, sbDoH, map[string]string{"198.51.100.1": "x.example.org"})
	if strings.Contains(body, "dns-cover") {
		t.Fatalf("没有节点命中伪装域名，就不该有 dns-cover:\n%s", body)
	}
}

func TestSingboxCoreVersion(t *testing.T) {
	for ua, want := range map[string][3]any{
		"SFA/1.14.2 (614; sing-box 1.14.2; language zh_CN)": {1, 14, true},
		"sing-box 1.12.0":   {1, 12, true},
		"sing-box/v1.13.5":  {1, 13, true},
		"HiddifyNext/2.5.7": {0, 0, false},
		"sing-box":          {0, 0, false},
	} {
		major, minor, ok := singboxCoreVersion(ua)
		if major != want[0] || minor != want[1] || ok != want[2] {
			t.Errorf("%q = %d.%d %v", ua, major, minor, ok)
		}
	}
}
