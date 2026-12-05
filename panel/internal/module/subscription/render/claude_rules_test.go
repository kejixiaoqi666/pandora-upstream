package render

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestClaudeTextProfiles(t *testing.T) {
	for _, f := range []Format{FormatClash, FormatClashPremium, FormatStash, FormatSurge, FormatSurfboard} {
		t.Run(string(f), func(t *testing.T) {
			n := sampleNodes()[0]
			n.CountryCode = "JP"
			n.Name = "Claude" // 节点与新策略重名时不能生成自引用。
			r := Request{RuleGroups: PresetRuleGroups(), Format: f, Nodes: []Node{n}, ProxyUUID: fixtureUUID, InfoLines: []string{"info"}}
			body, _, count := RenderRequest(r)
			s := string(body)
			ini := f == FormatSurge || f == FormatSurfboard
			group := `  - {name: Claude, type: select, proxies: ["Claude · 1"]}`
			if ini {
				group = "Claude = select, Claude · 1"
			}
			if count != 1 || !strings.Contains(s, "\n"+group+"\n") {
				t.Fatalf("节点计数 %d 或 Claude 成员不符", count)
			}
			download := strings.Index(s, "DOMAIN,downloads.claude.ai,节点选择\n")
			for _, line := range strings.Split(claudeRuleData, "\n") {
				want := line + ",Claude"
				if strings.HasPrefix(line, "IP-") {
					want += ",no-resolve"
				}
				want += "\n"
				if strings.HasPrefix(line, "IP-ASN,") && f != FormatClash && f != FormatSurge {
					if strings.Contains(s, "IP-ASN,") {
						t.Fatal("不应输出 ASN 规则")
					}
					continue
				}
				if strings.Count(s, want) != 1 || download < 0 || download >= strings.Index(s, want) {
					t.Fatalf("规则缺失、重复或优先级错误: %s", want)
				}
			}
			process := strings.Contains(s, "PROCESS-NAME")
			if process != (f == FormatClash || f == FormatSurge) || strings.Contains(s, "DOMAIN-SUFFIX,claude.com,节点选择") {
				t.Fatal("浏览器例外范围不符")
			}
			for _, line := range strings.Split(s, "\n") {
				// Claude 自己进程的兜底由 TestClaudeProcessFallback 守着，这里只看浏览器例外。
				if !strings.Contains(line, "PROCESS-NAME") || strings.Contains(line, claudeProcessRegex) {
					continue
				}
				if !strings.Contains(line, "AND,((") || !strings.Contains(line, "(DOMAIN-SUFFIX,claude.com)") || !strings.HasSuffix(line, ",节点选择") {
					t.Fatalf("进程规则不是精准交集: %s", line)
				}
				// 进程名只收通用浏览器（Chrome 与 WebKit），不收个人自用工具的名字。
				if !strings.Contains(line, "Google Chrome") && !strings.Contains(line, "WebKit") {
					t.Fatalf("进程规则里有通用浏览器之外的进程名: %s", line)
				}
				if f == FormatSurge && strings.Count(line, "PROCESS-NAME,") != 2 {
					t.Fatalf("Surge 的进程名应只有 Chrome 与 WebKit 两个: %s", line)
				}
			}
			if f == FormatClash {
				for _, pair := range [][2]string{{"DOMAIN-SUFFIX,events.statsigapi.net,节点选择", "DOMAIN-SUFFIX,statsigapi.net,Claude"}, {"DOMAIN,anthropic.auth0.com,Claude", "DOMAIN-SUFFIX,auth0.com,节点选择"}} {
					a, b := strings.Index(s, pair[0]), strings.Index(s, pair[1])
					if a < 0 || b <= a {
						t.Fatalf("规则顺序错误: %v", pair)
					}
				}
			}
			r.Nodes[0].Type = "unsupported"
			body, _, count = RenderRequest(r)
			fallback := "节点选择, type: select, proxies: [DIRECT]"
			if ini {
				fallback = "节点选择 = select, DIRECT"
			}
			if count != 0 || !strings.Contains(string(body), "DOMAIN-SUFFIX,claude.ai,REJECT\n") || !strings.Contains(string(body), fallback) || strings.Contains(string(body), "Claude · 1") {
				t.Fatal("协议不支持时应仅拒绝 Claude，普通策略仍可直连")
			}
		})
	}
}

// 任何格式都不写 GEOSITE：没有离线 GeoSite 包的客户端（如 iOS 的 Nextin）遇到它内核起不来。
// Clash Meta 里显式 Claude 规则之后紧接 Antigravity。
func TestClaudeNoGeosite(t *testing.T) {
	for _, tc := range []struct{ country, target string }{{"JP", "Claude"}, {"HK", "REJECT"}} {
		t.Run(tc.target, func(t *testing.T) {
			n := sampleNodes()[0]
			n.CountryCode = tc.country
			for _, f := range []Format{FormatClash, FormatClashPremium, FormatStash, FormatSurge, FormatSurfboard, FormatLoon, FormatQuantumultX, FormatSingbox, FormatURI, FormatShadowrocket, FormatSIP008} {
				body, _, _ := RenderRequest(Request{RuleGroups: PresetRuleGroups(), Format: f, Nodes: []Node{n}, ProxyUUID: fixtureUUID})
				s := string(body)
				if strings.Contains(strings.ToUpper(s), "GEOSITE,") {
					t.Errorf("%s 不应输出 GEOSITE 规则", f)
				}
				if f != FormatClash {
					continue
				}
				before, after, ok := strings.Cut(s, groupTextRules(f, PresetRuleGroups()[0], tc.target)+"\n")
				if !ok {
					t.Fatal("显式 Claude 规则缺失")
				}
				if !strings.Contains(before, "DOMAIN-SUFFIX,events.statsigapi.net,节点选择\n") || !strings.HasPrefix(after, "  - DOMAIN-KEYWORD,antigravity,") || !strings.Contains(after, "  - DOMAIN,browser-intake-datadoghq.com,节点选择\n") || !strings.Contains(after, "  - GEOIP,CN,DIRECT\n") {
					t.Fatal("Statsig 例外应在前，Antigravity、通用 AI 和国内直连规则应依次在后")
				}
			}
		})
	}
}

func TestClaudeSingboxProfiles(t *testing.T) {
	for _, ua := range []string{"", "sing-box 1.14.0"} {
		n := sampleNodes()[0]
		n.Name = "real"
		n.CountryCode = "JP"
		r := Request{RuleGroups: PresetRuleGroups(), Format: FormatSingbox, UA: ua, Nodes: []Node{n}, ProxyUUID: fixtureUUID, InfoLines: []string{"info"}}
		body, _, _ := RenderRequest(r)
		var doc singboxTemplateDoc
		if err := json.Unmarshal(body, &doc); err != nil {
			t.Fatal(err)
		}
		assertSingboxReferencesResolve(t, doc, string(body))
		found := false
		for _, o := range doc.Outbounds {
			if o["tag"] == "Claude" {
				found = o["type"] == "selector" && slices.Equal(anyStrings(o["outbounds"]), []string{"real"})
			}
		}
		if !found {
			t.Fatal("Claude selector 缺失或成员错误")
		}
		browser, download := -1, -1
		for i, rule := range doc.Route.Rules {
			if rule["outbound"] == "节点选择" && slices.Equal(anyStrings(rule["domain"]), []string{"downloads.claude.ai"}) {
				download = i
			}
			if rule["outbound"] == "节点选择" && slices.Equal(anyStrings(rule["domain_suffix"]), []string{"claude.com"}) {
				patterns := anyStrings(rule["process_path_regex"])
				if len(patterns) != 1 {
					t.Fatal("浏览器例外缺进程条件")
				}
				re := regexp.MustCompile(patterns[0])
				for path, want := range map[string]bool{"/App/Google Chrome Helper": true, `C:\Apps\Google Chrome.exe`: true, "/App/com.apple.WebKit.Networking": true, "/Google Chrome/helper": false, "/x/com.apple.WebKit.Networking2": false, "/notGoogle Chrome": false, `C:\Apps\ego.exe`: false, "/usr/bin/ego": false} {
					if re.MatchString(path) != want {
						t.Errorf("进程匹配 %q，期望 %v", path, want)
					}
				}
				browser = i
			}
			if rule["outbound"] == "Claude" && (browser < 0 || download < 0) {
				t.Fatal("Claude 规则遮蔽了例外")
			}
		}
		if browser < 0 || download < 0 || !strings.Contains(string(body), "160.79.104.0/21") || strings.Contains(string(body), "399358") {
			t.Fatal("sing-box 规则不完整或含不受支持的 ASN")
		}
		empty, text := renderSingboxDocFor(t, nil, ua, Options{})
		assertSingboxReferencesResolve(t, empty, text)
		if empty.Route.Final != "direct" || len(empty.Outbounds) != 1 || strings.Contains(text, `"Claude"`) {
			t.Fatal("无节点时不应引入新出站或悬空引用")
		}
	}
}

func TestClaudeNodeOnlyNameUnchanged(t *testing.T) {
	n := sampleNodes()[0]
	n.Name = "Claude"
	for _, f := range []Format{FormatLoon, FormatQuantumultX, FormatURI, FormatShadowrocket, FormatSIP008} {
		r := Request{RuleGroups: PresetRuleGroups(), Format: f, Nodes: []Node{n}, ProxyUUID: fixtureUUID}
		if got := prepare(r).nodes[0].Name; got != n.Name {
			t.Fatalf("%s: 节点订阅不应预留组名，得到 %q", f, got)
		}
		body, _, _ := RenderRequest(r)
		if strings.Contains(string(body), "downloads.claude.ai") || strings.Contains(string(body), "[Proxy Group]") {
			t.Fatalf("%s: 节点订阅中混入策略", f)
		}
	}
}

// Claude 进程兜底只写进 Clash Meta，排在 GEOIP,CN 之后、MATCH 之前；组没有候选（只有香港落地）时不写，免得 Claude 进程的其余流量被整体拒绝。
func TestClaudeProcessFallback(t *testing.T) {
	const line = "  - PROCESS-NAME-REGEX,(?i)^claude( helper.*)?$,Claude\n"
	re := regexp.MustCompile(claudeProcessRegex)
	for name, want := range map[string]bool{"claude": true, "Claude": true, "Claude Helper": true, "Claude Helper (Renderer)": true,
		"claude-code-helper": false, "myclaude": false, "Claude.exe": false} {
		if re.MatchString(name) != want {
			t.Fatalf("进程名 %q 命中=%v，应为 %v", name, !want, want)
		}
	}
	render := func(f Format, country string) string {
		n := sampleNodes()[0]
		n.CountryCode = country
		body, _, _ := RenderRequest(Request{RuleGroups: PresetRuleGroups(), Format: f, Nodes: []Node{n}, ProxyUUID: fixtureUUID})
		return string(body)
	}
	s := render(FormatClash, "JP")
	at, geoip, match := strings.Index(s, line), strings.Index(s, "  - GEOIP,CN,DIRECT\n"), strings.Index(s, "  - MATCH,节点选择")
	if strings.Count(s, line) != 1 || !(geoip < at && at < match) {
		t.Fatalf("兜底位置不对：GEOIP %d 兜底 %d MATCH %d", geoip, at, match)
	}
	if strings.Contains(render(FormatClash, "HK"), "PROCESS-NAME-REGEX,(?i)^claude") {
		t.Fatal("组没有候选时不该写进程兜底")
	}
	for _, f := range []Format{FormatClashPremium, FormatStash, FormatSurge, FormatSurfboard} {
		if strings.Contains(render(f, "JP"), "(?i)^claude") {
			t.Fatalf("%s 不该写进程兜底", f)
		}
	}
	if !strings.Contains(s, "  - DOMAIN,claude.googleapis.com,Claude\n") {
		t.Fatal("缺 claude.googleapis.com")
	}
}
