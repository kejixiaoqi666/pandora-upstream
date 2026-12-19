package render

import (
	"strings"
	"testing"
)

func TestShadowrocketConfigDNS(t *testing.T) {
	r := Request{Format: FormatShadowrocketConfig, Nodes: coverFixtureNodes(), ProxyUUID: "example", Covers: map[string]string{"203.0.113.10": "cdn.example.org"}, DoHURL: testDoH}
	r.Nodes[0].Name = "a,=\n[Rule]"
	body, _, count := RenderRequest(r)
	s := string(body)
	if count != 3 || strings.Count(s, "[Rule]") != 1 || strings.Count(s, testDoH) != 1 || !strings.Contains(s, "[Host]\ncdn.example.org = server:"+testDoH+"\n") || !strings.Contains(s, "dns-server = https://223.5.5.5/dns-query, https://doh.pub/dns-query\n") || strings.Contains(s, "#!MANAGED-CONFIG") || strings.Contains(s, "{{") {
		t.Fatal("配置分段、名称或 DNS 错误")
	}
	before := ConfigDigest(r, nil, "", "")
	r.SubscribeURL = "https://example.test/sub/demo.conf?target=shadowrocket-config"
	if ConfigDigest(r, nil, "", "") == before {
		t.Fatal("配置更新链接必须参与摘要")
	}
	for _, bad := range []string{"", "http://example.test/dns-query", testDoH + "\n[Rule]"} {
		r.DoHURL = bad
		b, _, _ := RenderRequest(r)
		if strings.Contains(string(b), "[Host]") || !strings.Contains(string(b), "203.0.113.10") {
			t.Fatal("没有可用私有 DoH 时不应替换入口")
		}
	}
	r.Format = DetectFormat("Shadowrocket/2.2", "")
	b, _, _ := RenderRequest(r)
	if r.Format != FormatShadowrocket || strings.Contains(string(b), "[General]") {
		t.Fatal("普通节点订阅不应切换配置格式")
	}
}

func TestShadowrocketEmptyConfigDoesNotSelectDirect(t *testing.T) {
	body, _, count := RenderRequest(Request{Format: FormatShadowrocketConfig})
	if count != 0 || !strings.Contains(string(body), "节点选择 = select, REJECT") {
		t.Fatal("无兼容节点不应改走直连")
	}
}
