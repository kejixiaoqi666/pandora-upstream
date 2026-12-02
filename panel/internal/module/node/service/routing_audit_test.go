package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// 下发给节点的规则只在用了审计时带 audit 键：没用审计的配置与加审计前逐字节一致（摘要不变，节点不重载）。
func TestConfigDocCarriesAuditOnlyWhenSet(t *testing.T) {
	id := uuid.MustParse("018f0000-0000-7000-8000-000000000098")
	proto := `{"dest":"www.apple.com:443","network":"tcp","security":"reality"}`
	plain := []routingLayer{{source: RoutingSource{Scope: routingScopeGlobal}, routes: []RoutingRule{
		{Matcher: json.RawMessage(`{"port":[6881]}`), OutboundTag: "block", Enabled: true},
	}}}
	d, err := buildNodeConfigDoc(id, "vless", 443, "node.example.com", proto, plain, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(d.JSON), `"audit"`) {
		t.Fatalf("没用审计不该出现 audit 键：%s", d.JSON)
	}
	audited := []routingLayer{{source: RoutingSource{Scope: routingScopeGlobal}, routes: []RoutingRule{
		{Matcher: json.RawMessage(`{"port":[6881]}`), OutboundTag: "block", Enabled: true, Audit: "BT", AuditID: 12},
	}}}
	d2, err := buildNodeConfigDoc(id, "vless", 443, "node.example.com", proto, audited, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Routes []map[string]any `json:"routes"`
	}
	if err := json.Unmarshal(d2.JSON, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Routes) != 1 || doc.Routes[0]["audit"] != float64(12) || strings.Contains(string(d2.JSON), `"BT"`) {
		t.Fatalf("应只带审计编号、不带名字：%s", d2.JSON)
	}
}

// 修订号：没填审计名的规则与加审计前一致；填了审计名修订号随之变化。
func TestRoutingRevisionAuditOmitEmpty(t *testing.T) {
	r := []RoutingRule{{Priority: 10, Matcher: json.RawMessage(`{}`), OutboundTag: "direct", Enabled: true}}
	a, err := routingRevision(nil, r)
	if err != nil {
		t.Fatal(err)
	}
	r[0].AuditID = 5 // 只有编号（读出时补不上名字）不影响修订号
	b, _ := routingRevision(nil, r)
	r[0].Audit = "BT"
	c, _ := routingRevision(nil, r)
	if a != b || a == c {
		t.Fatalf("修订号：%s %s %s", a, b, c)
	}
}

// 审计名校验：去首尾空白、超长与控制字符拒绝。
func TestValidateRoutingAuditName(t *testing.T) {
	in := RoutingInput{Routes: []RoutingRule{{Matcher: json.RawMessage(`{}`), OutboundTag: "direct", Enabled: true, Audit: "  BT 下载 ", AuditID: 9}}}
	if _, err := validateRoutingInput(&in); err != nil {
		t.Fatal(err)
	}
	if in.Routes[0].Audit != "BT 下载" || in.Routes[0].AuditID != 0 {
		t.Fatalf("应规范名字并清掉外来编号：%+v", in.Routes[0])
	}
	for _, bad := range []string{strings.Repeat("长", 33), "a\tb"} {
		in := RoutingInput{Routes: []RoutingRule{{Matcher: json.RawMessage(`{}`), OutboundTag: "direct", Enabled: true, Audit: bad}}}
		if _, err := validateRoutingInput(&in); err == nil {
			t.Fatalf("应拒绝审计名 %q", bad)
		}
	}
}
