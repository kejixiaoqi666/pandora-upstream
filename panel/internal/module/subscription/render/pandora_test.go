package render

import (
	"slices"
	"strings"
	"testing"
)

func pandoraFixtureNodes() []Node {
	return []Node{
		{Name: "HY3 东京", Type: "hy3", Host: "203.0.113.20", Port: 8443, Config: map[string]any{
			"cert_mode": "self", "cert_fingerprint": strings.Repeat("ab", 32), "hy3_caps": "fec,mp,tcp-fallback",
		}},
		{Name: "HY3 MASQUE", Type: "hy3", Host: "203.0.113.21", Port: 8443, Config: map[string]any{"hy3_mode": "masque"}},
		{Name: "Fless 香港", Type: "fless", Host: "203.0.113.22", Port: 443, Config: map[string]any{
			"server_names": []any{"www.example.com"}, "short_ids": []any{"0a1b2c3d"}, "public_key": "pubkey-placeholder",
			"carrier": "webdav", "topology": "asymmetric", "scope": strings.Repeat("1f", 16),
			"additional_listeners": []any{map[string]any{"listen": "203.0.113.23", "carrier": "direct"}},
		}},
		{Name: "Fraw 新加坡", Type: "fraw", Host: "node.example.test", Port: 9443, Config: map[string]any{
			"candidate_ips": []string{"203.0.113.24"}, "server_name": "node.example.test",
		}},
		{Name: "普通 HY2", Type: "hysteria2", Host: "203.0.113.25", Port: 443, Config: map[string]any{}},
	}
}

func TestParsePandoraTypes(t *testing.T) {
	if got := ParsePandoraTypes(" HY3, fraw ,unknown,fraw,,fless"); !slices.Equal(got, []string{"fless", "fraw", "hy3"}) {
		t.Fatalf("got %v", got)
	}
	if got := ParsePandoraTypes("fraw, FRAW-MEDIA"); !slices.Equal(got, []string{"fraw", "fraw-media"}) {
		t.Fatalf("模式能力：%v", got)
	}
	if got := ParsePandoraTypes(""); got != nil {
		t.Fatalf("空头应为 nil：%v", got)
	}
	if got := ParsePandoraTypes(strings.Repeat("hy3,", 60)); got != nil {
		t.Fatalf("超长头不解析：%v", got)
	}
}

// 只有 Clash Meta 且请求头声明了的类型才写自研协议节点；写法与 pdnd clientinput 的 Mihomo 扩展导入同形。
func TestPandoraNodesOnlyForDeclaredClients(t *testing.T) {
	body, _, count := RenderRequest(Request{Format: FormatClash, Nodes: pandoraFixtureNodes(), ProxyUUID: fixtureUUID,
		PandoraTypes: []string{"fless", "fraw", "hy3"}, NodeUID: 4242})
	s := string(body)
	if count != 4 {
		t.Fatalf("应写 4 个节点（MASQUE 跳过），得 %d:\n%s", count, s)
	}
	for _, want := range []string{
		`type: "hy3"`, `password: "` + fixtureUUID + `"`, `pandora: {caps: "fec,tcp-fallback", certificate_sha256: "` + strings.Repeat("ab", 32) + `"}`,
		`type: "fless"`, `scope: "` + strings.Repeat("1f", 16) + `"`, `user_id: 4242`, `downlink: {`, `server: "203.0.113.23"`,
		`type: "fraw"`, `endpoint: "https://node.example.test:9443"`, `user: "4242"`, `candidate_ips: ["203.0.113.24"]`,
		`version: 1`, `wire_version: 1`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("缺 %s:\n%s", want, s)
		}
	}
	// 节点能回落不等于客户端要强制走 TCP：不写 tcp_fallback，客户端先 UDP、不通才回落。
	if strings.Contains(s, "tcp_fallback") {
		t.Fatalf("不应写 tcp_fallback:\n%s", s)
	}
	if strings.Contains(s, "HY3 MASQUE") {
		t.Fatalf("MASQUE 节点不该写给专属客户端:\n%s", s)
	}

	// 只声明 hy3：fless、fraw 不出
	body, _, _ = RenderRequest(Request{Format: FormatClash, Nodes: pandoraFixtureNodes(), ProxyUUID: fixtureUUID,
		PandoraTypes: []string{"hy3"}, NodeUID: 4242})
	if s := string(body); strings.Contains(s, `type: "fless"`) || strings.Contains(s, `type: "fraw"`) || !strings.Contains(s, `type: "hy3"`) {
		t.Fatalf("只该出声明过的类型:\n%s", s)
	}

	// 没带请求头、Clash Premium、sing-box：一律不出自研协议
	for _, r := range []Request{
		{Format: FormatClash, Nodes: pandoraFixtureNodes(), ProxyUUID: fixtureUUID},
		{Format: FormatClashPremium, Nodes: pandoraFixtureNodes(), ProxyUUID: fixtureUUID, PandoraTypes: []string{"fless", "fraw", "hy3"}, NodeUID: 1},
		{Format: FormatSingbox, Nodes: pandoraFixtureNodes(), ProxyUUID: fixtureUUID, PandoraTypes: []string{"fless", "fraw", "hy3"}, NodeUID: 1},
	} {
		body, _, count := RenderRequest(r)
		s := string(body)
		if count > 1 || strings.Contains(s, "fless") || strings.Contains(s, "fraw") || strings.Contains(s, `"hy3"`) {
			t.Fatalf("%s 不该出自研协议（count=%d）:\n%s", r.Format, count, s)
		}
	}
}

// Fraw 媒体模式节点只给声明了 fraw-media 的客户端；没声明的跳过（旧核心会拒绝整条节点）。
func TestPandoraFrawMediaNeedsDeclaredMode(t *testing.T) {
	nodes := []Node{{Name: "Fraw 媒体", Type: "fraw", Host: "node.example.test", Port: 9443, Config: map[string]any{
		"candidate_ips": []string{"203.0.113.24"}, "mode": "media",
	}}}
	body, _, count := RenderRequest(Request{Format: FormatClash, Nodes: nodes, ProxyUUID: fixtureUUID, PandoraTypes: []string{"fraw"}, NodeUID: 7})
	if count != 0 || strings.Contains(string(body), `type: "fraw"`) {
		t.Fatalf("没声明 fraw-media 不该写媒体节点（count=%d）:\n%s", count, body)
	}
	body, _, count = RenderRequest(Request{Format: FormatClash, Nodes: nodes, ProxyUUID: fixtureUUID, PandoraTypes: []string{"fraw", "fraw-media"}, NodeUID: 7})
	if s := string(body); count != 1 || !strings.Contains(s, `mode: "media"`) {
		t.Fatalf("声明后应写 mode=media（count=%d）:\n%s", count, s)
	}
}

// 缺用户号时 fraw 与非对称 fless 写不出（宁可跳过，不给客户端一个连不上的节点）。
func TestPandoraNodesNeedNodeUID(t *testing.T) {
	body, _, count := RenderRequest(Request{Format: FormatClash, Nodes: pandoraFixtureNodes(), ProxyUUID: fixtureUUID,
		PandoraTypes: []string{"fless", "fraw", "hy3"}})
	if s := string(body); count != 2 || strings.Contains(s, `type: "fless"`) || strings.Contains(s, `type: "fraw"`) {
		t.Fatalf("缺用户号时应只剩 hy3 与 hysteria2（count=%d）:\n%s", count, s)
	}
}

// 专属协议节点不进自动选择与故障转移，只能手选；另有「专属协议」手动组。
func TestPandoraNodesStayOutOfAutoGroups(t *testing.T) {
	groupLine := func(s, name string) string {
		for _, l := range strings.Split(s, "\n") {
			if strings.HasPrefix(l, "  - {name: "+name+",") {
				return l
			}
		}
		return ""
	}
	exclusive := []string{"HY3 东京", "Fless 香港", "Fraw 新加坡"}
	body, _, _ := RenderRequest(Request{Format: FormatClash, Nodes: pandoraFixtureNodes(), ProxyUUID: fixtureUUID,
		PandoraTypes: []string{"fless", "fraw", "hy3"}, NodeUID: 4242})
	s := string(body)
	for _, g := range []string{"自动选择", "故障转移"} {
		line := groupLine(s, g)
		if line == "" || !strings.Contains(line, "普通 HY2") {
			t.Fatalf("%s 应有通用节点:\n%s", g, s)
		}
		for _, n := range exclusive {
			if strings.Contains(line, n) {
				t.Fatalf("%s 不该含专属协议节点 %s:\n%s", g, n, line)
			}
		}
	}
	group := groupLine(s, "专属协议")
	if group == "" || strings.Contains(group, "普通 HY2") {
		t.Fatalf("专属协议组只放专属协议节点:\n%s", s)
	}
	for _, n := range exclusive {
		if !strings.Contains(group, n) {
			t.Fatalf("专属协议组缺 %s:\n%s", n, group)
		}
		// 节点选择与流媒体里仍可手选
		for _, g := range []string{"节点选择", "流媒体"} {
			if !strings.Contains(groupLine(s, g), n) {
				t.Fatalf("%s 里该能手选 %s", g, n)
			}
		}
	}
	if !strings.Contains(groupLine(s, "节点选择"), "专属协议") {
		t.Fatalf("节点选择应能切到专属协议组:\n%s", s)
	}

	// 只有专属协议节点时，自动组不能为空，仍放全部节点
	only := pandoraFixtureNodes()[2:4]
	body, _, _ = RenderRequest(Request{Format: FormatClash, Nodes: only, ProxyUUID: fixtureUUID,
		PandoraTypes: []string{"fless", "fraw", "hy3"}, NodeUID: 4242})
	if line := groupLine(string(body), "自动选择"); !strings.Contains(line, "Fless 香港") || !strings.Contains(line, "Fraw 新加坡") {
		t.Fatalf("只有专属节点时自动选择仍要有节点:\n%s", body)
	}

	// 没有专属协议节点（没带请求头）时不出现专属协议组
	body, _, _ = RenderRequest(Request{Format: FormatClash, Nodes: pandoraFixtureNodes(), ProxyUUID: fixtureUUID})
	if strings.Contains(string(body), "专属协议") {
		t.Fatalf("没有专属协议节点不该有专属协议组:\n%s", body)
	}
}
