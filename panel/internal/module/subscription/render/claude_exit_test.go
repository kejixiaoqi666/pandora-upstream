package render

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestClaudeExitCountry(t *testing.T) {
	for _, tc := range []struct {
		name string
		node Node
		want bool
	}{
		{"jp", Node{CountryCode: "JP"}, true},
		{"us", Node{CountryCode: "US"}, true},
		{"hk", Node{CountryCode: "HK"}, false},
		{"hk lowercase", Node{CountryCode: "hk"}, false},
		{"hk padded", Node{CountryCode: " HK "}, false},
		{"unset", Node{}, true},
		{"name only", Node{Name: "🇭🇰 香港"}, true},
		{"group only", Node{ChainGroup: "g", CountryCode: "JP"}, true},
		{"code only", Node{ChainCode: 1, CountryCode: "JP"}, true},
		{"info", Node{info: true, CountryCode: "JP"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newRuleGroupSet(PresetRuleGroups()[:1])
			c.consider(tc.node)
			if (len(c.cands[0]) != 0) != tc.want {
				t.Fatalf("admitted=%v, want %v", len(c.cands[0]) != 0, tc.want)
			}
		})
	}
}

func TestClaudeExitProfileMatrix(t *testing.T) {
	node := func(name, country string) Node {
		n := sampleNodes()[0]
		n.Name, n.CountryCode = name, country
		return n
	}
	good := node("日本入口", "JP")
	second := node("美国", "US")
	hk := node("香港", "HK")
	unknown := node("未标注", "")
	chain := func(name, landingCountry string) Node {
		n := node(name, landingCountry)
		n.ChainGroup, n.ChainCode = "group", 2
		return n
	}
	usExit := chain("香港入口·美国落地", "US")
	hkExit := chain("新加坡入口·香港落地", "HK")
	unsetExit := chain("香港入口·未标注落地", "")
	for _, tc := range []struct {
		name  string
		nodes []Node
		want  []string
	}{
		{"mixed", []Node{hk, good, unknown, usExit, hkExit, second}, []string{good.Name, unknown.Name, usExit.Name, second.Name}},
		{"one good", []Node{good}, []string{good.Name}},
		{"hk only", []Node{hk}, nil},
		{"unknown", []Node{unknown}, []string{unknown.Name}},
		{"chain hk entry us exit", []Node{usExit}, []string{usExit.Name}},
		{"chain sg entry hk exit", []Node{hkExit}, nil},
		{"chain unset exit", []Node{unsetExit}, []string{unsetExit.Name}},
		{"empty", nil, nil},
	} {
		for _, profile := range []Request{
			{Format: FormatClash}, {Format: FormatClash, ClashFakeIP: true}, {Format: FormatClashPremium},
			{Format: FormatStash}, {Format: FormatSurge}, {Format: FormatSurfboard},
			{Format: FormatSingbox}, {Format: FormatSingbox, UA: "sing-box 1.14.0"},
		} {
			label := string(profile.Format) + profile.UA
			if profile.ClashFakeIP {
				label += "-fake-ip"
			}
			t.Run(tc.name+"/"+label, func(t *testing.T) {
				profile.Nodes, profile.InfoLines, profile.ProxyUUID, profile.RuleGroups = tc.nodes, []string{"info"}, fixtureUUID, PresetRuleGroups()
				body, _, count := RenderRequest(profile)
				if count != len(tc.nodes) {
					t.Fatalf("ordinary node count=%d, want %d", count, len(tc.nodes))
				}
				if profile.Format == FormatSingbox {
					checkClaudeExitJSON(t, body, tc.nodes, tc.want)
					return
				}
				ini := profile.Format == FormatSurge || profile.Format == FormatSurfboard
				s := string(body)
				group, manual, final := "  - {name: Claude,", "  - {name: 节点选择,", "MATCH,节点选择"
				wantGroup := group + " type: select, proxies: [" + joinQuoted(tc.want) + "]}"
				if ini {
					group, manual, final = "Claude = ", "节点选择 = ", "FINAL,节点选择"
					wantGroup = group + "select, " + strings.Join(tc.want, ", ")
				}
				target := "REJECT"
				if len(tc.want) > 0 {
					target = "Claude"
					if !strings.Contains(s, "\n"+wantGroup+"\n") {
						t.Fatalf("missing exact group %s", wantGroup)
					}
				} else if strings.Contains(s, "\n"+group) || strings.Contains(s, ",Claude\n") || strings.Contains(s, ",Claude,no-resolve") {
					t.Fatal("empty or dangling Claude group")
				}
				for _, match := range strings.Split(claudeRuleData, "\n") {
					if strings.HasPrefix(match, "IP-ASN,") && profile.Format != FormatClash && profile.Format != FormatSurge {
						continue
					}
					line := match + "," + target
					if strings.HasPrefix(match, "IP-") {
						line += ",no-resolve"
					}
					if !strings.Contains(s, line+"\n") {
						t.Fatalf("missing %s", line)
					}
				}
				_, rest, ok := strings.Cut(s, "\n"+manual)
				members, _, _ := strings.Cut(rest, "\n")
				if !ok || !strings.Contains(s, final+"\n") || (count == 0 && !strings.Contains(members, "DIRECT")) {
					t.Fatal("ordinary manual/final policy changed")
				}
				for _, n := range tc.nodes {
					if !strings.Contains(members, n.Name) {
						t.Fatalf("ordinary selector lost %s", n.Name)
					}
				}
			})
		}
	}
}

func checkClaudeExitJSON(t *testing.T, body []byte, nodes []Node, want []string) {
	t.Helper()
	var doc singboxTemplateDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	assertSingboxReferencesResolve(t, doc, string(body))
	found := false
	var manual []string
	for _, o := range doc.Outbounds {
		switch o["tag"] {
		case "Claude":
			found = true
			if o["type"] != "selector" || !slices.Equal(anyStrings(o["outbounds"]), want) {
				t.Fatalf("unexpected Claude selector %v", o)
			}
		case "节点选择":
			manual = anyStrings(o["outbounds"])
		}
	}
	if found != (len(want) > 0) {
		t.Fatalf("Claude selector present=%v; want members %v", found, want)
	}
	final := "direct"
	if len(nodes) > 0 {
		final = "节点选择"
	}
	if doc.Route.Final != final {
		t.Fatalf("final=%v, want %v", doc.Route.Final, final)
	}
	for _, n := range nodes {
		if !slices.Contains(manual, n.Name) {
			t.Fatalf("ordinary selector lost %s", n.Name)
		}
	}
	for _, match := range strings.Split(claudeRuleData, "\n") {
		kind, value, _ := strings.Cut(match, ",")
		field := map[string]string{"DOMAIN": "domain", "DOMAIN-SUFFIX": "domain_suffix", "DOMAIN-KEYWORD": "domain_keyword", "IP-CIDR": "ip_cidr", "IP-CIDR6": "ip_cidr"}[kind]
		if kind == "IP-ASN" {
			continue
		}
		seen := false
		for _, r := range doc.Route.Rules {
			if r["process_path_regex"] != nil || !slices.Contains(anyStrings(r[field]), value) {
				continue
			}
			seen = true
			if found && (r["action"] != "route" || r["outbound"] != "Claude") || !found && (r["action"] != "reject" || r["outbound"] != nil) {
				t.Fatalf("wrong action for %s: %v", match, r)
			}
		}
		if !seen {
			t.Fatalf("missing %s", match)
		}
	}
}
