package render

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// 分流组都关着（Request.RuleGroups 为空，新装的缺省）：任何格式里都不出现组、组的规则与预置组的特殊规则，
// 文本格式的规则段也不留空行。
func TestRuleGroupsOffWritesNothing(t *testing.T) {
	nodes := sampleNodes()
	for _, f := range []Format{
		FormatClash, FormatClashPremium, FormatStash, FormatSingbox, FormatSurfboard, FormatSurge,
		FormatLoon, FormatQuantumultX, FormatSIP008, FormatShadowrocket, FormatURI,
	} {
		t.Run(string(f), func(t *testing.T) {
			body, _, count := RenderRequest(Request{Format: f, Nodes: nodes, ProxyUUID: fixtureUUID})
			s := string(body)
			if count == 0 && f != FormatSIP008 {
				t.Fatal("节点没写出来")
			}
			for _, banned := range []string{"Claude", "Antigravity", "claude", "anthropic", "cloudcode", "PROCESS-NAME", "process_path_regex", "GEOSITE"} {
				if strings.Contains(s, banned) {
					t.Fatalf("关着的分流组不该出现 %q", banned)
				}
			}
			switch f {
			case FormatClashPremium, FormatStash:
				if !strings.Contains(s, "\nrules:\n  - GEOIP,CN,DIRECT\n  - MATCH,节点选择\n") {
					t.Fatalf("规则段应只剩国内直连与兜底：%s", s)
				}
			case FormatSurfboard, FormatSurge:
				if !strings.Contains(s, "\n[Rule]\nGEOIP,CN,DIRECT\n") {
					t.Fatalf("规则段应只剩国内直连与兜底：%s", s)
				}
			case FormatClash:
				// 通用 AI 规则紧跟在内网、广告与 Copilot 规则（以及提前的 events.statsigapi.net）后面
				if !strings.Contains(s, "  - DOMAIN-SUFFIX,events.statsigapi.net,节点选择\n  - DOMAIN,browser-intake-datadoghq.com,节点选择\n") {
					t.Fatal("没有分流组时通用 AI 规则应紧接在前置规则后")
				}
			case FormatSingbox:
				var doc singboxTemplateDoc
				if err := json.Unmarshal(body, &doc); err != nil {
					t.Fatal(err)
				}
				assertSingboxReferencesResolve(t, doc, s)
			}
		})
	}
}

// 改名：预置 Claude 组改叫 AI 助手后，组名与规则去向都换成新名字，特殊规则照旧跟着这组；节点叫旧名字也不再被改名。
func TestRuleGroupsRename(t *testing.T) {
	groups := PresetRuleGroups()[:1]
	groups[0].Name = "AI 助手"
	n := sampleNodes()[1]
	n.Name, n.CountryCode = "Claude", "JP"
	for _, f := range []Format{FormatClash, FormatClashPremium, FormatSurge, FormatSingbox} {
		t.Run(string(f), func(t *testing.T) {
			body, _, _ := RenderRequest(Request{Format: f, Nodes: []Node{n}, ProxyUUID: fixtureUUID, RuleGroups: groups})
			s := string(body)
			if f == FormatSingbox {
				var doc singboxTemplateDoc
				if err := json.Unmarshal(body, &doc); err != nil {
					t.Fatal(err)
				}
				assertSingboxReferencesResolve(t, doc, s)
				found := false
				for _, o := range doc.Outbounds {
					if o["tag"] == "AI 助手" {
						found = slices.Equal(anyStrings(o["outbounds"]), []string{"Claude"})
					}
				}
				if !found || !strings.Contains(s, `"outbound": "AI 助手"`) || !strings.Contains(s, "process_path_regex") {
					t.Fatal("sing-box 里组名、规则去向或浏览器例外不对")
				}
				return
			}
			group := `  - {name: AI 助手, type: select, proxies: ["Claude"]}`
			if f == FormatSurge {
				group = "AI 助手 = select, Claude"
			}
			if !strings.Contains(s, "\n"+group+"\n") {
				t.Fatalf("缺少改名后的组 %s", group)
			}
			if !strings.Contains(s, "DOMAIN-SUFFIX,claude.ai,AI 助手\n") || strings.Contains(s, ",Claude\n") {
				t.Fatal("规则去向应是新组名")
			}
			if !strings.Contains(s, "DOMAIN,downloads.claude.ai,节点选择\n") {
				t.Fatal("预置组的前置特殊规则应照旧")
			}
		})
	}
}

// 改规则、改可用节点：自建一组，规则按类型写进各格式（IP 带 no-resolve，IP-ASN 只给 Clash Meta 与 Surge，
// sing-box 按字段分条），排除的落地国家不进组，不排除的（含香港）都进。
func TestRuleGroupsCustomRulesAndCountries(t *testing.T) {
	node := func(name, cc string) Node {
		n := sampleNodes()[1]
		n.Name, n.CountryCode = name, cc
		return n
	}
	nodes := []Node{node("香港", "HK"), node("日本", "JP"), node("美国", "US")}
	g := RuleGroup{
		Name:             "流媒体专线",
		Rules:            []string{"DOMAIN-SUFFIX,video.example", "DOMAIN,api.video.example", "DOMAIN-KEYWORD,videox", "IP-CIDR,198.51.100.0/24", "IP-CIDR6,2001:db8::/32", "IP-ASN,64500"},
		ExcludeCountries: []string{"JP"},
	}
	for _, f := range []Format{FormatClash, FormatClashPremium, FormatStash, FormatSurfboard, FormatSurge} {
		t.Run(string(f), func(t *testing.T) {
			body, _, _ := RenderRequest(Request{Format: f, Nodes: nodes, ProxyUUID: fixtureUUID, RuleGroups: []RuleGroup{g}})
			s := string(body)
			group := `  - {name: 流媒体专线, type: select, proxies: ["香港", "美国"]}`
			if f == FormatSurge || f == FormatSurfboard {
				group = "流媒体专线 = select, 香港, 美国"
			}
			if !strings.Contains(s, "\n"+group+"\n") {
				t.Fatalf("组成员不对，要 %s", group)
			}
			for _, want := range []string{
				"DOMAIN-SUFFIX,video.example,流媒体专线\n", "DOMAIN,api.video.example,流媒体专线\n", "DOMAIN-KEYWORD,videox,流媒体专线\n",
				"IP-CIDR,198.51.100.0/24,流媒体专线,no-resolve\n", "IP-CIDR6,2001:db8::/32,流媒体专线,no-resolve\n",
			} {
				if strings.Count(s, want) != 1 {
					t.Fatalf("缺少或重复 %q", want)
				}
			}
			asn := strings.Contains(s, "IP-ASN,64500,流媒体专线,no-resolve\n")
			if asn != (f == FormatClash || f == FormatSurge) {
				t.Fatalf("IP-ASN 只给 Clash Meta 与 Surge：有=%v", asn)
			}
			if strings.Contains(s, "PROCESS-NAME") || strings.Contains(s, "GEOSITE") || strings.Contains(s, "DOMAIN-WILDCARD") || strings.Contains(s, "cloudcode") {
				t.Fatal("自建组不带预置组的特殊规则")
			}
		})
	}
	t.Run("singbox", func(t *testing.T) {
		body, _, _ := RenderRequest(Request{Format: FormatSingbox, Nodes: nodes, ProxyUUID: fixtureUUID, RuleGroups: []RuleGroup{g}})
		var doc singboxTemplateDoc
		if err := json.Unmarshal(body, &doc); err != nil {
			t.Fatal(err)
		}
		assertSingboxReferencesResolve(t, doc, string(body))
		var members []string
		for _, o := range doc.Outbounds {
			if o["tag"] == "流媒体专线" {
				members = anyStrings(o["outbounds"])
			}
		}
		if !slices.Equal(members, []string{"香港", "美国"}) {
			t.Fatalf("成员 %v", members)
		}
		want := map[string][]string{
			"domain_suffix": {"video.example"}, "domain": {"api.video.example"}, "domain_keyword": {"videox"},
			"ip_cidr": {"198.51.100.0/24", "2001:db8::/32"},
		}
		got := 0
		for _, r := range doc.Route.Rules {
			if r["outbound"] != "流媒体专线" {
				continue
			}
			got++
			for field, values := range want {
				if r[field] != nil && !slices.Equal(anyStrings(r[field]), values) {
					t.Fatalf("%s = %v，要 %v", field, r[field], values)
				}
			}
		}
		if got != len(want) {
			t.Fatalf("sing-box 应按字段分 %d 条，实际 %d", len(want), got)
		}
	})
	// 全部节点都被排除：不写组，规则改指 REJECT
	t.Run("all excluded", func(t *testing.T) {
		only := g
		only.ExcludeCountries = []string{"HK", "JP", "US"}
		body, _, _ := RenderRequest(Request{Format: FormatClashPremium, Nodes: nodes, ProxyUUID: fixtureUUID, RuleGroups: []RuleGroup{only}})
		s := string(body)
		if strings.Contains(s, "{name: 流媒体专线") || !strings.Contains(s, "DOMAIN-SUFFIX,video.example,REJECT\n") {
			t.Fatal("没有候选时不写组、规则拒绝")
		}
	})
}

// 关一组只去掉这一组：两组预置只开 Antigravity 时，Claude 的组、规则与特殊规则都不出现。
func TestRuleGroupsOneOff(t *testing.T) {
	n := sampleNodes()[1]
	n.CountryCode = "JP"
	body, _, _ := RenderRequest(Request{Format: FormatClash, Nodes: []Node{n}, ProxyUUID: fixtureUUID, RuleGroups: PresetRuleGroups()[1:]})
	s := string(body)
	if strings.Contains(s, "Claude") || strings.Contains(s, "claude") || strings.Contains(s, "GEOSITE,anthropic") {
		t.Fatal("关掉的 Claude 组不该出现")
	}
	if !strings.Contains(s, "{name: Antigravity, type: select") || !strings.Contains(s, "DOMAIN-REGEX,"+antigravityDomainRegex+",Antigravity\n") {
		t.Fatal("开着的 Antigravity 组应照旧")
	}
}

// 库里被手工改坏时的兜底：撞保留名、重名、没名字的组丢掉，认不出类型的规则跳过，不拖垮整份订阅。
func TestRuleGroupsDropsBadGroups(t *testing.T) {
	groups := []RuleGroup{
		{Name: "节点选择", Rules: []string{"DOMAIN,a.example"}},
		{Name: "", Rules: []string{"DOMAIN,b.example"}},
		{Name: "好组", Rules: []string{"DOMAIN,c.example", "PROCESS-NAME,evil", "MATCH"}},
		{Name: "好组", Rules: []string{"DOMAIN,d.example"}},
	}
	set := newRuleGroupSet(groups)
	if names := set.names(); !slices.Equal(names, []string{"好组"}) {
		t.Fatalf("留下的组 %v", names)
	}
	body, _, _ := RenderRequest(Request{Format: FormatSurge, Nodes: sampleNodes()[1:2], ProxyUUID: fixtureUUID, RuleGroups: groups})
	s := string(body)
	if strings.Contains(s, "a.example") || strings.Contains(s, "b.example") || strings.Contains(s, "d.example") || strings.Contains(s, "evil") || !strings.Contains(s, "DOMAIN,c.example,好组\n") {
		t.Fatalf("坏组或坏规则没被丢掉：%s", s)
	}
}

// 组名带 &（「Antigravity & Google」）：Clash 系流式 YAML、Surge 一行写法与 sing-box 里组名和规则去向都原样写出。
func TestRuleGroupsAmpersandName(t *testing.T) {
	groups := PresetRuleGroups()[1:]
	const name = "Antigravity & Google"
	groups[0].Name = name
	groups[0].Rules = append(groups[0].Rules, "DOMAIN-SUFFIX,google.com")
	n := sampleNodes()[1]
	n.Name, n.CountryCode = "JP-1", "JP"
	for _, f := range []Format{FormatClash, FormatClashPremium, FormatStash, FormatSurfboard, FormatSurge, FormatSingbox} {
		t.Run(string(f), func(t *testing.T) {
			body, _, _ := RenderRequest(Request{Format: f, Nodes: []Node{n}, ProxyUUID: fixtureUUID, RuleGroups: groups})
			s := string(body)
			switch f {
			case FormatSingbox:
				var doc singboxTemplateDoc
				if err := json.Unmarshal(body, &doc); err != nil {
					t.Fatal(err)
				}
				assertSingboxReferencesResolve(t, doc, s)
				// encoding/json 把 & 写成 &，解开后是原组名；引用是否都对得上由上面的 assertSingboxReferencesResolve 查
				found := false
				for _, o := range doc.Outbounds {
					if o["tag"] == name {
						found = slices.Equal(anyStrings(o["outbounds"]), []string{"JP-1"})
					}
				}
				if !found {
					t.Fatal("sing-box 里缺少新组名的 selector")
				}
			case FormatSurfboard, FormatSurge:
				if !strings.Contains(s, "\n"+name+" = select, JP-1\n") || !strings.Contains(s, "DOMAIN-SUFFIX,google.com,"+name+"\n") {
					t.Fatalf("缺少组或规则：%s", s)
				}
			default:
				if !strings.Contains(s, "\n  - {name: "+name+", type: select, proxies: [\"JP-1\"]}\n") || !strings.Contains(s, "DOMAIN-SUFFIX,google.com,"+name+"\n") {
					t.Fatalf("缺少组或规则：%s", s)
				}
			}
		})
	}
}
