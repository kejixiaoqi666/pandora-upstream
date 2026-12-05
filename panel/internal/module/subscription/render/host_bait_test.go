package render

import (
	"strings"
	"testing"
)

// 命中的地址换成诱饵（端口 0 不换），没命中的不动；原切片不被改；全不命中时原样返回。
func TestWithHostBait(t *testing.T) {
	nodes := []Node{
		{Name: "台湾", Host: "TW.example.test", Port: 443},
		{Name: "日本", Host: "jp.example.test", Port: 443},
		{Name: "台湾中转", Host: "tw.example.test", Port: 8443},
	}
	bait := func(host string) (string, int, bool) {
		if host == "tw.example.test" {
			return "bait.example.test", 0, true
		}
		return "", 0, false
	}
	out := WithHostBait(nodes, bait)
	if out[0].Host != "bait.example.test" || out[0].Port != 443 || out[2].Host != "bait.example.test" || out[2].Port != 8443 {
		t.Fatalf("命中的应换诱饵且端口不变：%+v", out)
	}
	if out[1].Host != "jp.example.test" {
		t.Fatalf("没命中的不该换：%+v", out[1])
	}
	if nodes[0].Host != "TW.example.test" {
		t.Fatal("原切片不该被改")
	}
	withPort := WithHostBait(nodes, func(string) (string, int, bool) { return "198.51.100.7", 9443, true })
	if withPort[1].Host != "198.51.100.7" || withPort[1].Port != 9443 {
		t.Fatalf("配了端口应一并换：%+v", withPort[1])
	}
	none := WithHostBait(nodes, func(string) (string, int, bool) { return "", 0, false })
	if &none[0] != &nodes[0] {
		t.Fatal("全不命中应原样返回")
	}
	if got := WithHostBait(nodes, nil); &got[0] != &nodes[0] {
		t.Fatal("没有诱饵函数应原样返回")
	}
}

// 换成诱饵后握手里的名字不跟着变：没配 SNI 的 TLS 线路钉上原地址当 SNI，没配 host 的 ws 钉上原地址当 Host；
// 配了的不动，REALITY 的 SNI（借用站点）不动；输入的 Config 不被改。
func TestWithHostBaitPinsHandshakeNames(t *testing.T) {
	nodes := []Node{
		{Name: "trojan", Type: "trojan", Host: "Node.example.test", Port: 443, Config: map[string]any{"tls": true, "network": "tcp"}},
		{Name: "ws", Type: "vless", Host: "node.example.test", Port: 80, Config: map[string]any{"network": "ws", "path": "/w", "security": "none"}},
		{Name: "sni", Type: "trojan", Host: "node.example.test", Port: 8443, Config: map[string]any{"tls": true, "server_name": "cdn.example.test", "host": "h.example.test"}},
		{Name: "reality", Type: "vless", Host: "node.example.test", Port: 9443, Config: map[string]any{"security": "reality", "server_names": []any{"www.example.com"}, "public_key": "pk", "short_ids": []any{"0a"}}},
	}
	out := WithHostBait(nodes, func(h string) (string, int, bool) {
		if h == "node.example.test" {
			return "198.51.100.7", 0, true
		}
		return "", 0, false
	})
	if out[0].Config["server_name"] != "Node.example.test" || out[0].Config["host"] != "Node.example.test" {
		t.Fatalf("没配 SNI 的 TLS 线路应钉上原地址：%+v", out[0].Config)
	}
	if out[1].Config["host"] != "node.example.test" {
		t.Fatalf("没配 host 的 ws 应钉上原地址：%+v", out[1].Config)
	}
	if out[2].Config["server_name"] != "cdn.example.test" || out[2].Config["host"] != "h.example.test" {
		t.Fatalf("配了的不该改：%+v", out[2].Config)
	}
	if _, ok := out[3].Config["server_name"]; ok {
		t.Fatalf("REALITY 不该写 server_name：%+v", out[3].Config)
	}
	if _, ok := nodes[0].Config["server_name"]; ok || len(nodes[1].Config) != 3 {
		t.Fatal("输入的 Config 不该被改")
	}
	// 渲染出来：连接地址是诱饵，SNI 与 Host 仍是原地址，REALITY 的 SNI 仍是借用站点
	body, _, _ := RenderRequest(Request{Format: FormatSingbox, Nodes: out, ProxyUUID: fixtureUUID})
	s := string(body)
	for _, want := range []string{`"server": "198.51.100.7"`, `"server_name": "Node.example.test"`, `"Host": "node.example.test"`, `"server_name": "www.example.com"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("sing-box 输出缺 %s", want)
		}
	}
	if strings.Contains(s, `"server_name": "198.51.100.7"`) || strings.Contains(s, `"Host": "198.51.100.7"`) {
		t.Fatal("SNI 或 Host 不该是诱饵地址")
	}
}
