package route

import (
	"net/netip"
	"strings"
	"testing"
)

func mustRuleSet(t *testing.T, content string) *RuleSet {
	t.Helper()
	rs, err := CompileRuleSet([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

// rule_set：命中集合里任一域名类条目或网段即可；与同一条规则的其他条件是与关系。
func TestRuleSetMatcher(t *testing.T) {
	cn := mustRuleSet(t, `{"domain":["exact.example"],"domain_suffix":[".cn.example"],"domain_keyword":["kw"],"ip_cidr":["198.51.100.0/24","2001:db8::/32"]}`)
	ads := mustRuleSet(t, `{"domain_suffix":["ads.example"]}`)
	e, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"rule_set": "ads"}, OutboundTag: "block"},
		{Matcher: map[string]any{"rule_set": []any{"cn"}, "port": float64(443)}, OutboundTag: "direct"},
	}, map[string]bool{"direct": true, "block": true, "proxy": true}, "proxy", map[string]*RuleSet{"cn": cn, "ads": ads})
	if err != nil {
		t.Fatal(err)
	}
	ip := netip.MustParseAddr
	cases := []struct {
		m    Meta
		want string
	}{
		{Meta{Domain: "x.ads.example", Port: 80}, "block"},
		{Meta{Domain: "EXACT.example.", Port: 443}, "direct"},
		{Meta{Domain: "a.cn.example", Port: 443}, "direct"},
		{Meta{Domain: "a.cn.example", Port: 80}, "proxy"}, // 端口不符
		{Meta{Domain: "hasKW.org", Port: 443}, "direct"},
		{Meta{Domain: "notcn.example", Port: 443}, "proxy"},
		{Meta{IP: ip("198.51.100.9"), Port: 443}, "direct"},
		{Meta{IP: ip("::ffff:198.51.100.9"), Port: 443}, "direct"},
		{Meta{IP: ip("2001:db8::5"), Port: 443}, "direct"},
		{Meta{IP: ip("203.0.113.1"), Port: 443}, "proxy"},
		// 域名没命中但已解析出的 IP 命中：规则集按「或」，照样命中
		{Meta{Domain: "other.org", IP: ip("198.51.100.1"), Port: 443}, "direct"},
	}
	for _, c := range cases {
		if got := e.Match(c.m); got != c.want {
			t.Errorf("%+v：得 %s，应 %s", c.m, got, c.want)
		}
	}
}

func TestRuleSetCompileRejects(t *testing.T) {
	for _, bad := range []string{
		`{"geoip":["cn"]}`,        // 未知键
		`{"domain":[""]}`,         // 空值
		`{"ip_cidr":["not-ip"]}`,  // 坏网段
		`[]`,                      // 不是对象
		`{"domain_suffix":"a.b"}`, // 类型不对
	} {
		if _, err := CompileRuleSet([]byte(bad)); err == nil {
			t.Errorf("%s 应被拒绝", bad)
		}
	}
	if _, err := CompileStrict([]RawRule{{Matcher: map[string]any{"rule_set": "missing"}, OutboundTag: "a"}},
		map[string]bool{"a": true}, "a", nil); err == nil || !strings.Contains(err.Error(), "规则集") {
		t.Errorf("引用不存在的规则集应整表拒绝，得 %v", err)
	}
}
