package render

import (
	"encoding/json"
	"strings"
	"testing"
)

// ac.luji.ai 默认走代理（用户 2026-11-13）：带分流规则的格式都要有这条，而且排在国内直连之前。
func TestProxyDomainBeforeDirect(t *testing.T) {
	for _, f := range []Format{FormatClash, FormatClashPremium, FormatStash, FormatSurge, FormatSurfboard} {
		body, _, _ := RenderRequest(Request{Format: f, Nodes: sampleNodes(), ProxyUUID: fixtureUUID})
		s := string(body)
		rule := strings.Index(s, "DOMAIN-SUFFIX,ac.luji.ai,节点选择")
		direct := strings.Index(s, ",DIRECT")
		if f == FormatClash {
			direct = strings.Index(s, "DOMAIN-SUFFIX,cn,DIRECT")
		}
		if rule < 0 || direct < 0 || rule > direct {
			t.Fatalf("%s: ac.luji.ai 规则缺失或排在直连之后: %d %d", f, rule, direct)
		}
	}

	body, _, _ := RenderRequest(Request{Format: FormatSingbox, Nodes: sampleNodes(), ProxyUUID: fixtureUUID})
	var cfg struct {
		Route struct {
			Rules []map[string]any `json:"rules"`
			Final string           `json:"final"`
		} `json:"route"`
	}
	if err := json.Unmarshal(body, &cfg); err != nil {
		t.Fatal(err)
	}
	rule, cn := -1, -1
	for i, r := range cfg.Route.Rules {
		if b, _ := json.Marshal(r["domain_suffix"]); string(b) == `["ac.luji.ai"]` && r["outbound"] == cfg.Route.Final {
			rule = i
		}
		if _, ok := r["rule_set"]; ok && r["outbound"] == "direct" {
			cn = i
		}
	}
	if rule < 0 || cn < 0 || rule > cn {
		t.Fatalf("sing-box: ac.luji.ai 规则缺失或排在国内直连之后: %d %d", rule, cn)
	}
}
