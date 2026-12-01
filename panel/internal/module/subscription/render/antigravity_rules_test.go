package render

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestAntigravityTextProfiles(t *testing.T) {
	for _, f := range []Format{FormatClash, FormatClashPremium, FormatStash, FormatSurge, FormatSurfboard} {
		t.Run(string(f), func(t *testing.T) {
			nodes := []Node{nodeByName(t, "ss-aes128"), nodeByName(t, "ss-chacha")}
			nodes[0].Name = antigravityGroup
			body, _, count := RenderRequest(Request{RuleGroups: PresetRuleGroups(), Format: f, Nodes: nodes, ProxyUUID: fixtureUUID, InfoLines: []string{"info"}})
			s := string(body)
			ini := f == FormatSurge || f == FormatSurfboard
			group := `  - {name: Antigravity, type: select, proxies: ["Antigravity · 1", "ss-chacha"]}`
			if ini {
				group = "Antigravity = select, Antigravity · 1, ss-chacha"
			}
			if count != 2 || !strings.Contains(s, "\n"+group+"\n") || strings.Contains(group, "info") {
				t.Fatalf("节点计数 %d 或 Antigravity 成员不符", count)
			}
			for _, rule := range antigravityRuleData {
				if strings.Count(s, rule+","+antigravityGroup+"\n") != 1 {
					t.Fatalf("规则缺失或重复: %s", rule)
				}
			}
			// DOMAIN-WILDCARD 只给 Surge；Clash Meta 换成同义的 DOMAIN-REGEX（Clash Verge Rev 等内核不认 DOMAIN-WILDCARD，整份配置报错）
			wildcard := "DOMAIN-WILDCARD,*cloudcode*.googleapis.com," + antigravityGroup
			if strings.Contains(s, wildcard) != (f == FormatSurge) {
				t.Fatalf("%s 的 wildcard 支持范围不符", f)
			}
			regex := "DOMAIN-REGEX," + antigravityDomainRegex + "," + antigravityGroup + "\n"
			if strings.Contains(s, regex) != (f == FormatClash) {
				t.Fatalf("%s 的 cloudcode 正则兜底范围不符", f)
			}

			body, _, count = RenderRequest(Request{RuleGroups: PresetRuleGroups(), Format: f, Nodes: []Node{{Name: "bad", Type: "unsupported"}}, ProxyUUID: fixtureUUID})
			s = string(body)
			if count != 0 || strings.Contains(s, "Antigravity = select") || strings.Contains(s, "name: Antigravity") {
				t.Fatal("无候选时不应生成悬空 Antigravity 组")
			}
			for _, rule := range antigravityRuleData {
				if strings.Count(s, rule+",REJECT\n") != 1 {
					t.Fatalf("无候选时规则没有严格拒绝: %s", rule)
				}
			}
		})
	}
}

func TestAntigravityClashMetaBeforeGeneralAIAndDirect(t *testing.T) {
	body := clashMetaBody(t)
	antigravity := strings.Index(body, "DOMAIN-KEYWORD,antigravity,Antigravity")
	gemini := strings.Index(body, "DOMAIN,ai.google.dev,节点选择")
	direct := strings.Index(body, "DOMAIN-SUFFIX,cn,DIRECT")
	if antigravity < 0 || gemini <= antigravity || direct <= gemini {
		t.Fatalf("Antigravity、通用 AI、国内直连顺序错误: %d %d %d", antigravity, gemini, direct)
	}
}

// Antigravity 组排除香港出口（用户 2026-11-29 定）；只剩香港时规则严格拒绝、不出组。
func TestAntigravityExcludesHongKong(t *testing.T) {
	hk, jp := nodeByName(t, "ss-aes128"), nodeByName(t, "ss-chacha")
	hk.CountryCode, jp.CountryCode = " hk ", "JP"
	for _, f := range []Format{FormatClash, FormatClashPremium, FormatStash, FormatSurge, FormatSurfboard, FormatSingbox} {
		t.Run(string(f), func(t *testing.T) {
			body, _, count := RenderRequest(Request{RuleGroups: PresetRuleGroups(), Format: f, Nodes: []Node{hk, jp}, ProxyUUID: fixtureUUID})
			s := string(body)
			var members []string
			switch f {
			case FormatSingbox:
				var doc singboxTemplateDoc
				if err := json.Unmarshal(body, &doc); err != nil {
					t.Fatal(err)
				}
				for _, o := range doc.Outbounds {
					if o["tag"] == antigravityGroup {
						members = anyStrings(o["outbounds"])
					}
				}
			case FormatSurge, FormatSurfboard:
				if _, rest, ok := strings.Cut(s, "\n"+antigravityGroup+" = select, "); ok {
					line, _, _ := strings.Cut(rest, "\n")
					members = strings.Split(line, ", ")
				}
			default:
				if _, rest, ok := strings.Cut(s, "{name: "+antigravityGroup+", type: select, proxies: ["); ok {
					line, _, _ := strings.Cut(rest, "]}")
					members = strings.Split(strings.ReplaceAll(line, `"`, ""), ", ")
				}
			}
			if count != 2 || !slices.Equal(members, []string{jp.Name}) {
				t.Fatalf("Antigravity 成员应只有非香港节点，得到 %v（节点数 %d）", members, count)
			}

			body, _, _ = RenderRequest(Request{RuleGroups: PresetRuleGroups(), Format: f, Nodes: []Node{hk}, ProxyUUID: fixtureUUID})
			s = string(body)
			if strings.Contains(s, "Antigravity = select") || strings.Contains(s, "name: Antigravity") || strings.Contains(s, `"tag": "Antigravity"`) {
				t.Fatal("只有香港节点时不应生成 Antigravity 组")
			}
			if f != FormatSingbox && !strings.Contains(s, "DOMAIN-KEYWORD,antigravity,REJECT") {
				t.Fatal("只有香港节点时 Antigravity 规则应严格拒绝")
			}
			if f == FormatSingbox && strings.Contains(s, `"outbound": "Antigravity"`) {
				t.Fatal("只有香港节点时 sing-box 规则不应指向 Antigravity")
			}
		})
	}
}

func TestAntigravitySingboxProfiles(t *testing.T) {
	nodes := []Node{nodeByName(t, "ss-aes128"), nodeByName(t, "ss-chacha")}
	body, _, count := RenderRequest(Request{RuleGroups: PresetRuleGroups(), Format: FormatSingbox, Nodes: nodes, ProxyUUID: fixtureUUID, InfoLines: []string{"info"}})
	var doc singboxTemplateDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	assertSingboxReferencesResolve(t, doc, string(body))
	if count != 2 {
		t.Fatalf("节点数 = %d", count)
	}
	found := false
	for _, o := range doc.Outbounds {
		if o["tag"] == antigravityGroup {
			found = o["type"] == "selector" && slices.Equal(anyStrings(o["outbounds"]), []string{nodes[0].Name, nodes[1].Name})
		}
	}
	if !found {
		t.Fatal("Antigravity selector 缺失或含信息节点")
	}
	keyword, domains, wildcard := false, false, false
	for _, rule := range doc.Route.Rules {
		if rule["outbound"] != antigravityGroup || rule["action"] != "route" {
			continue
		}
		keyword = keyword || slices.Equal(anyStrings(rule["domain_keyword"]), []string{"antigravity"})
		domains = domains || slices.Contains(anyStrings(rule["domain"]), "cloudcode-pa.googleapis.com")
		for _, pattern := range anyStrings(rule["domain_regex"]) {
			wildcard = wildcard || regexp.MustCompile(pattern).MatchString("new-cloudcode-api.googleapis.com")
		}
	}
	if !keyword || !domains || !wildcard {
		t.Fatalf("sing-box Antigravity 规则不完整: keyword=%v domains=%v wildcard=%v", keyword, domains, wildcard)
	}

	empty, text := renderSingboxDocFor(t, nil, "sing-box 1.14.0", Options{})
	assertSingboxReferencesResolve(t, empty, text)
	if strings.Contains(text, `"tag": "Antigravity"`) || !strings.Contains(text, `"action": "reject"`) || !strings.Contains(text, `"antigravity"`) {
		t.Fatal("无节点时应无 Antigravity 出站且规则严格拒绝")
	}
}

func TestAntigravityNodeOnlyFormatsUnchanged(t *testing.T) {
	for _, f := range []Format{FormatLoon, FormatQuantumultX, FormatURI, FormatShadowrocket, FormatSIP008} {
		body, _, _ := RenderRequest(Request{RuleGroups: PresetRuleGroups(), Format: f, Nodes: sampleNodes()[:1], ProxyUUID: fixtureUUID})
		if strings.Contains(string(body), antigravityGroup) || strings.Contains(string(body), "cloudcode") {
			t.Fatalf("%s 节点型订阅不应混入 Antigravity 策略", f)
		}
	}
}

// Clash Meta 的 Antigravity 组只收 googleapis.com 下名字带 cloudcode 的域名：别的名字里带 cloudcode 的域名（如 cloudcode.cn）
// 不能进组（组里没有节点时整组规则是 REJECT，会把这些站点拒掉）。按渲染出的规则逐条匹配，不看写法。
func TestAntigravityClashFallbackStaysOnGoogleapis(t *testing.T) {
	body, _, _ := RenderRequest(Request{RuleGroups: PresetRuleGroups(), Format: FormatClash, Nodes: []Node{nodeByName(t, "ss-aes128")}, ProxyUUID: fixtureUUID})
	var rules [][2]string // 类型、值
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "- ")
		kind, rest, ok := strings.Cut(line, ",")
		value, target, ok2 := strings.Cut(rest, ",")
		if ok && ok2 && target == antigravityGroup {
			rules = append(rules, [2]string{kind, value})
		}
	}
	matches := func(domain string) bool {
		for _, r := range rules {
			switch r[0] {
			case "DOMAIN":
				if domain == r[1] {
					return true
				}
			case "DOMAIN-SUFFIX":
				if domain == r[1] || strings.HasSuffix(domain, "."+r[1]) {
					return true
				}
			case "DOMAIN-KEYWORD":
				if strings.Contains(domain, r[1]) {
					return true
				}
			case "DOMAIN-REGEX":
				if regexp.MustCompile(r[1]).MatchString(domain) {
					return true
				}
			default:
				t.Fatalf("未覆盖的规则类型 %s", r[0])
			}
		}
		return false
	}
	for _, d := range []string{"cloudcode.cn", "www.cloudcode.cn", "mycloudcode.example.com", "cloudcode.googleapis.com.example.com"} {
		if matches(d) {
			t.Errorf("%s 不该进 Antigravity 组", d)
		}
	}
	for _, d := range []string{"cloudcode-pa.googleapis.com", "staging-cloudcode-pa.googleapis.com", "x.newcloudcode.googleapis.com"} {
		if !matches(d) {
			t.Errorf("%s 应进 Antigravity 组", d)
		}
	}
}
