package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
)

// 规则引用入口上不存在的出站、或改名后与入口已有出站同名：报错（调用方据此不注入）；
// geosite 条件改写成 rule_set，用到的规则集并进文档并按摘要去重。
func TestChainRouteSections(t *testing.T) {
	gid := uuid.New()
	g := chainRouteGroup{
		outbounds: []model.NodeOutbound{{GroupID: &gid, Tag: "nf", Type: "shadowsocks", Settings: `{"server":"a"}`}},
		routes:    []model.NodeRoute{{GroupID: &gid, Matcher: `{"geosite":"netflix"}`, OutboundTag: "nf"}},
	}
	resolve := func(kind, value string) (RuleSetData, error) {
		return RuleSetData{SHA256: kind + value}, nil
	}
	outs, routes, used, err := chainRouteSections(g, "cr-", []chainRouteMember{{code: 3}, {code: 5}}, map[string]bool{"chain-3": true}, resolve)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"o": outs, "r": routes})
	if !strings.Contains(string(b), `"tag":"cr-nf"`) || !strings.Contains(string(b), `"rule_set":["geosite-netflix"]`) ||
		!strings.Contains(string(b), `"chain_code":[3,5]`) || len(used) != 1 {
		t.Fatalf("注入内容不对：%s used=%v", b, used)
	}

	if _, _, _, err := chainRouteSections(g, "cr-", []chainRouteMember{{code: 3}}, map[string]bool{"cr-nf": true}, resolve); err == nil {
		t.Fatal("改名后撞名应报错")
	}
	bad := g
	bad.routes = []model.NodeRoute{{GroupID: &gid, Matcher: `{}`, OutboundTag: "ghost"}}
	if _, _, _, err := chainRouteSections(bad, "cr-", []chainRouteMember{{code: 3}}, map[string]bool{}, resolve); err == nil || !strings.Contains(err.Error(), "ghost") {
		t.Fatalf("引用不存在的出站应报错：%v", err)
	}

	cfg := map[string]json.RawMessage{"rule_sets": json.RawMessage(`{"geoip-cn":"x"}`)}
	doc := NodeConfigDoc{RuleSets: []RuleSetData{{SHA256: "x"}}}
	if err := mergeDocRuleSets(cfg, &doc, used); err != nil {
		t.Fatal(err)
	}
	if string(cfg["rule_sets"]) != `{"geoip-cn":"x","geosite-netflix":"geositenetflix"}` || len(doc.RuleSets) != 2 || doc.RuleSets[0].SHA256 != "geositenetflix" {
		t.Fatalf("规则集合并不对：%s %v", cfg["rule_sets"], doc.RuleSets)
	}
}
