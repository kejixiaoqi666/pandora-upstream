package render

import (
	"strings"
	"testing"
)

const testDoH = "https://panel.example.com/pfx/tok0123456789abcdef/dns-query"

func coverFixtureNodes() []Node {
	return []Node{
		{Name: "香港 01", Type: "shadowsocks", Host: "203.0.113.10", Port: 8388, Config: map[string]any{"method": "aes-128-gcm"}},
		{Name: "香港 02", Type: "shadowsocks", Host: "203.0.113.10", Port: 8389, Config: map[string]any{"method": "aes-128-gcm"}},
		{Name: "日本 01", Type: "shadowsocks", Host: "jp.example.net", Port: 8388, Config: map[string]any{"method": "aes-128-gcm"}},
	}
}

func TestClashMetaCoverHost(t *testing.T) {
	body, _, count := RenderRequest(Request{
		Format: FormatClash, Nodes: coverFixtureNodes(), ProxyUUID: fixtureUUID,
		Covers: map[string]string{"203.0.113.10": "cdn.example.org"}, DoHURL: testDoH,
	})
	s := string(body)
	if count != 3 {
		t.Fatalf("节点数 = %d", count)
	}
	if strings.Contains(s, "203.0.113.10") {
		t.Fatalf("订阅里不该出现真实入口 IP:\n%s", s)
	}
	if got := strings.Count(s, `server: "cdn.example.org"`); got != 2 {
		t.Fatalf("两个同地址节点都该用伪装域名，得到 %d 个:\n%s", got, s)
	}
	if !strings.Contains(s, `server: "jp.example.net"`) {
		t.Fatalf("没配伪装域名的节点保持原 server:\n%s", s)
	}
	want := "  proxy-server-nameserver: [\"https://223.5.5.5/dns-query#DIRECT\", \"https://doh.pub/dns-query#DIRECT\"]\n  proxy-server-nameserver-policy:\n    \"cdn.example.org\": [\"" + testDoH + "\"]\n"
	if !strings.Contains(s, want) {
		t.Fatalf("proxy-server-nameserver-policy 的位置或内容不对:\n%s", s)
	}
	if strings.Count(s, "proxy-server-nameserver-policy") != 1 {
		t.Fatalf("policy 只该出现一次:\n%s", s)
	}
}

func TestClashCoverNeedsBothInputs(t *testing.T) {
	plain, _, _ := RenderRequest(Request{Format: FormatClash, Nodes: coverFixtureNodes(), ProxyUUID: fixtureUUID})
	for name, req := range map[string]Request{
		"只有 Covers": {Format: FormatClash, Nodes: coverFixtureNodes(), ProxyUUID: fixtureUUID, Covers: map[string]string{"203.0.113.10": "cdn.example.org"}},
		"只有 DoHURL": {Format: FormatClash, Nodes: coverFixtureNodes(), ProxyUUID: fixtureUUID, DoHURL: testDoH},
		"没有命中的地址":   {Format: FormatClash, Nodes: coverFixtureNodes(), ProxyUUID: fixtureUUID, Covers: map[string]string{"198.51.100.1": "x.example.org"}, DoHURL: testDoH},
	} {
		body, _, _ := RenderRequest(req)
		if string(body) != string(plain) {
			t.Errorf("%s：输出应与不带伪装域名时逐字节相同", name)
		}
	}
}

func TestCoverHostOnlyForClashMeta(t *testing.T) {
	covers := map[string]string{"203.0.113.10": "cdn.example.org"}
	for _, f := range []Format{FormatClashPremium, FormatSurge, FormatURI} {
		body, _, _ := RenderRequest(Request{
			Format: f, Nodes: coverFixtureNodes(), ProxyUUID: fixtureUUID, Covers: covers, DoHURL: testDoH,
		})
		if strings.Contains(string(body), "cdn.example.org") || strings.Contains(string(body), "dns-query") {
			t.Errorf("%s 不该带伪装域名与 DoH 配置", f)
		}
	}
}

func TestCoverHostSkippedNodeNotListed(t *testing.T) {
	// 节点写不出（不支持的组合）时，它的伪装域名不进 dns 段
	nodes := []Node{{Name: "坏", Type: "nosuchproto", Host: "203.0.113.10", Port: 1}}
	body, _, _ := RenderRequest(Request{
		Format: FormatClash, Nodes: nodes, ProxyUUID: fixtureUUID,
		Covers: map[string]string{"203.0.113.10": "cdn.example.org"}, DoHURL: testDoH,
	})
	if strings.Contains(string(body), "proxy-server-nameserver-policy") {
		t.Fatalf("没有写出任何使用伪装域名的节点，就不该有 policy:\n%s", body)
	}
}

// 备用解析：Clash Meta 把主 DoH、备用 DoH、明文 DNS 写进同一个解析列表，Stash 只带 DoH 备用（它的文档只写了 DoH）。
func TestCoverBackupNameservers(t *testing.T) {
	covers := map[string]string{"203.0.113.10": "cdn.example.org"}
	backup := "https://backup.example.net/pfx/tok0123456789abcdef/dns-query"
	req := Request{
		Format: FormatClash, Nodes: coverFixtureNodes(), ProxyUUID: fixtureUUID, Covers: covers, DoHURL: testDoH,
		DoHBackups: []string{backup}, DNSBackups: []string{"udp://192.0.2.7:4003", "tcp://192.0.2.7:4003"},
	}
	body, _, _ := RenderRequest(req)
	want := `    "cdn.example.org": ["` + testDoH + `", "` + backup + `", "udp://192.0.2.7:4003", "tcp://192.0.2.7:4003"]` + "\n"
	if !strings.Contains(string(body), want) {
		t.Fatalf("Clash Meta 解析列表不对:\n%s", body)
	}

	stash := Request{
		Format: FormatStash, Nodes: coverFixtureNodes()[:1], ProxyUUID: fixtureUUID, Covers: covers, DoHURL: testDoH,
		DoHBackups: req.DoHBackups, DNSBackups: req.DNSBackups,
	}
	body, _, _ = RenderRequest(stash)
	if !strings.Contains(string(body), `proxy-server-nameserver: ["`+testDoH+`", "`+backup+`"]`) {
		t.Fatalf("Stash 应带主 DoH 与备用 DoH:\n%s", body)
	}
	if strings.Contains(string(body), "udp://") || strings.Contains(string(body), "tcp://") {
		t.Fatalf("Stash 不带明文 DNS:\n%s", body)
	}

	// 没有备用时输出与改前逐字节一致
	req.DoHBackups, req.DNSBackups = nil, nil
	plain, _, _ := RenderRequest(req)
	req.Covers = nil
	if !strings.Contains(string(plain), `"cdn.example.org": ["`+testDoH+`"]`+"\n") {
		t.Fatalf("没配备用时只该有主 DoH:\n%s", plain)
	}
}

func TestLoonCoverHost(t *testing.T) {
	covers := map[string]string{"203.0.113.10": "cdn.example.org"}
	body, ct, count := RenderRequest(Request{
		Format: FormatLoon, Nodes: coverFixtureNodes(), ProxyUUID: fixtureUUID, Covers: covers, DoHURL: testDoH,
	})
	s := string(body)
	if count != 3 || !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("count = %d, content-type = %q", count, ct)
	}
	if strings.Contains(s, "203.0.113.10") {
		t.Fatalf("订阅里不该出现真实入口 IP:\n%s", s)
	}
	if !strings.HasPrefix(s, "[Host]\ncdn.example.org = server:"+testDoH+"\n\n[Proxy]\n") {
		t.Fatalf("[Host] 段不对:\n%s", s)
	}
	if got := strings.Count(s, "cdn.example.org,"); got != 2 {
		t.Fatalf("两个同地址节点都该用伪装域名，得到 %d 个:\n%s", got, s)
	}
	if !strings.Contains(s, "jp.example.net,") {
		t.Fatalf("没配伪装域名的节点保持原 server:\n%s", s)
	}
	// 没有伪装域名：仍是只有节点行的原写法
	plain, _, _ := RenderRequest(Request{Format: FormatLoon, Nodes: coverFixtureNodes(), ProxyUUID: fixtureUUID})
	if strings.Contains(string(plain), "[Host]") || strings.Contains(string(plain), "[Proxy]") {
		t.Fatalf("没有伪装域名时不该分段:\n%s", plain)
	}
}

func TestStashCoverHost(t *testing.T) {
	covers := map[string]string{"203.0.113.10": "cdn.example.org"}
	ipOnly := []Node{
		{Name: "香港 01", Type: "shadowsocks", Host: "203.0.113.10", Port: 8388, Config: map[string]any{"method": "aes-128-gcm"}},
		{Name: "新加坡 01", Type: "shadowsocks", Host: "203.0.113.20", Port: 8388, Config: map[string]any{"method": "aes-128-gcm"}},
	}
	body, _, count := RenderRequest(Request{Format: FormatStash, Nodes: ipOnly, ProxyUUID: fixtureUUID, Covers: covers, DoHURL: testDoH})
	s := string(body)
	if count != 2 {
		t.Fatalf("节点数 = %d", count)
	}
	if strings.Contains(s, "203.0.113.10") || !strings.Contains(s, `server: "cdn.example.org"`) {
		t.Fatalf("命中的节点该写伪装域名:\n%s", s)
	}
	if !strings.Contains(s, "203.0.113.20") {
		t.Fatalf("没配伪装域名的 IP 节点保持原样:\n%s", s)
	}
	if !strings.Contains(s, "log-level: info\ndns:\n  default-nameserver: [223.5.5.5, 119.29.29.29]\n  proxy-server-nameserver: [\""+testDoH+"\"]\n") {
		t.Fatalf("dns 段不对:\n%s", s)
	}
	// 有别的域名节点时整份不写：proxy-server-nameserver 会让那个域名也去问只认伪装域名的 DoH
	body, _, _ = RenderRequest(Request{Format: FormatStash, Nodes: coverFixtureNodes(), ProxyUUID: fixtureUUID, Covers: covers, DoHURL: testDoH})
	if strings.Contains(string(body), "cdn.example.org") || strings.Contains(string(body), "dns-query") {
		t.Fatalf("含别的域名节点时 Stash 不该写伪装域名:\n%s", body)
	}
}
