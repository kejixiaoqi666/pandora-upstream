package route

import (
	"encoding/json"
	"fmt"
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

// rule_set：命中集合里任一域名类条目或网段即可；与同一条规则的其他条件是与关系；多个规则集是或关系。
func TestRuleSetMatcher(t *testing.T) {
	cn := mustRuleSet(t, `{"domain":["exact.example"],"domain_suffix":[".cn.example"],"domain_keyword":["kw"],"ip_cidr":["198.51.100.0/24","2001:db8::/32","192.0.2.7"]}`)
	ads := mustRuleSet(t, `{"domain_suffix":["ads.example"]}`)
	e, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"rule_set": "ads"}, OutboundTag: "block"},
		{Matcher: map[string]any{"rule_set": []any{"cn"}, "port": float64(443)}, OutboundTag: "direct"},
		{Matcher: map[string]any{"rule_set": []any{"ads", "cn"}, "port": float64(8443)}, OutboundTag: "block"},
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
		{Meta{Domain: "notads.example", Port: 80}, "proxy"}, // 后缀落在标签边界上
		{Meta{Domain: "EXACT.example.", Port: 443}, "direct"},
		{Meta{Domain: "sub.exact.example", Port: 443}, "proxy"}, // domain 是精确匹配
		{Meta{Domain: "cn.example", Port: 443}, "direct"},
		{Meta{Domain: "a.cn.example", Port: 80}, "proxy"}, // 端口不符
		{Meta{Domain: "haskw.org", Port: 443}, "direct"},
		{Meta{Domain: "notcn.example", Port: 443}, "proxy"},
		{Meta{IP: ip("198.51.100.9"), Port: 443}, "direct"},
		{Meta{IP: ip("::ffff:198.51.100.9"), Port: 443}, "direct"},
		{Meta{IP: ip("2001:db8::5"), Port: 443}, "direct"},
		{Meta{IP: ip("192.0.2.7"), Port: 443}, "direct"}, // 不带掩码的单个地址
		{Meta{IP: ip("192.0.2.8"), Port: 443}, "proxy"},
		{Meta{IP: ip("203.0.113.1"), Port: 443}, "proxy"},
		// 域名没命中但已解析出的 IP 命中：规则集按「或」，照样命中
		{Meta{Domain: "other.org", IP: ip("198.51.100.1"), Port: 443}, "direct"},
		// 第三条引用两份规则集，命中任一即可
		{Meta{IP: ip("198.51.100.1"), Port: 8443}, "block"},
		{Meta{Domain: "y.ads.example", Port: 8443}, "block"},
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

// 上限按内容字节算：正好等于上限的收，多一个字节就拒。
func TestRuleSetSizeLimit(t *testing.T) {
	build := func(size int) []byte {
		head, tail := `{"domain":["`, `"]}`
		return []byte(head + strings.Repeat("a", size-len(head)-len(tail)) + tail)
	}
	if _, err := CompileRuleSet(build(MaxRuleSetBytes)); err != nil {
		t.Fatalf("正好 %d 字节应能装: %v", MaxRuleSetBytes, err)
	}
	if _, err := CompileRuleSet(build(MaxRuleSetBytes + 1)); err == nil || !strings.Contains(err.Error(), "上限") {
		t.Fatalf("超过上限应拒绝，得 %v", err)
	}
}

// 规则集走索引（index.go）：大表、小表的后缀与网段，逐条结果都与逐个比较一致；改成只查 small 或漏查网段时这里变红。
func TestRuleSetIndexMatchesNaive(t *testing.T) {
	for _, n := range []int{3, smallSuffixMax + 1, 2000} {
		var suffixes, cidrs []string
		var prefixes []netip.Prefix
		for i := range n {
			suffixes = append(suffixes, fmt.Sprintf("s%d.example", i))
			p := netip.PrefixFrom(netip.AddrFrom4([4]byte{10, byte(i >> 8), byte(i), 0}), 24)
			cidrs = append(cidrs, p.String())
			prefixes = append(prefixes, p)
		}
		raw, _ := json.Marshal(map[string][]string{"domain_suffix": suffixes, "ip_cidr": cidrs})
		rs := mustRuleSet(t, string(raw))
		domains := []string{"s0.example", "a.s1.example", "xs1.example", fmt.Sprintf("b.s%d.example", n-1), fmt.Sprintf("s%d.example", n), "example", ""}
		ips := []netip.Addr{netip.MustParseAddr("10.0.0.9"), netip.MustParseAddr("::ffff:10.0.1.1"),
			netip.AddrFrom4([4]byte{10, byte((n - 1) >> 8), byte(n - 1), 255}), netip.AddrFrom4([4]byte{10, byte(n >> 8), byte(n), 1}), {}}
		for _, d := range domains {
			for _, ip := range ips {
				want := (d != "" && naiveSuffix(suffixes, d)) || (ip.IsValid() && naiveIP(prefixes, ip))
				if got := rs.match(d, ip); got != want {
					t.Errorf("%d 条，%q %v：索引 %v，逐个比较 %v", n, d, ip, got, want)
				}
			}
		}
	}
}
