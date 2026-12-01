package route

import (
	"fmt"
	"net/netip"
	"testing"
)

// countingResolve 按表返回解析结果（没有的返回空，即解析失败），并记被调了几次、问的是哪个名字。
type countingResolve struct {
	table map[string][]string
	calls int
	hosts []string
}

func (c *countingResolve) fn(host string) []netip.Addr {
	c.calls++
	c.hosts = append(c.hosts, host)
	var out []netip.Addr
	for _, s := range c.table[host] {
		out = append(out, netip.MustParseAddr(s))
	}
	return out
}

// IP 类条件按需解析域名目标：比到第一个要看 IP 的条件才解析，一次 Match 最多一次，任一地址命中即算命中，
// 解析失败这些条件不命中、接着往下比。规则自己的 ip_cidr 与规则集里的网段条目（geoip 展开出来的）同一个口径；
// 规则集先比域名类条目，命中了不解析。改前域名目标一律不比 IP 类条件，「IP 段 → 拦截」靠泛解析域名就能绕过。
func TestIPRulesResolveDomainOnDemand(t *testing.T) {
	cidrBlock := RawRule{Matcher: map[string]any{"ip_cidr": []any{"10.0.0.0/8", "2001:db8::/32"}}, OutboundTag: "block"}
	geoRelay := RawRule{Matcher: map[string]any{"rule_set": "geoip-us"}, OutboundTag: "relay"}
	mixedRelay := RawRule{Matcher: map[string]any{"rule_set": "mixed"}, OutboundTag: "relay"}
	suffixDirect := RawRule{Matcher: map[string]any{"domain_suffix": "safe.test"}, OutboundTag: "direct"}
	portRelay := RawRule{Matcher: map[string]any{"port": 8443}, OutboundTag: "relay"}
	table := map[string][]string{
		"in.test":       {"10.1.2.3"},
		"second.test":   {"203.0.113.9", "10.9.9.9"}, // 第一个不在网段，第二个在
		"v6.test":       {"2001:db8::7"},
		"mapped.test":   {"::ffff:10.0.0.5"},
		"out.test":      {"203.0.113.9"},
		"us.test":       {"8.8.8.8"},
		"x.safe.test":   {"10.0.0.1"},
		"nip.test":      {"10.0.0.1"},
		"10.0.0.1.test": {"10.0.0.1"},
	}
	sets := map[string]*RuleSet{
		"geoip-us": mustRuleSet(t, `{"ip_cidr":["8.8.8.0/24"]}`),
		"mixed":    mustRuleSet(t, `{"domain_suffix":["safe.test"],"ip_cidr":["8.8.8.0/24"]}`),
	}
	cases := []struct {
		name      string
		rules     []RawRule
		meta      Meta
		noResolve bool // Meta.ResolveIP 为 nil（改前的行为）
		want      string
		calls     int
	}{
		{name: "解析出的地址在网段", rules: []RawRule{cidrBlock}, meta: Meta{Domain: "in.test"}, want: "block", calls: 1},
		{name: "域名带大写与结尾点，按规范名解析", rules: []RawRule{cidrBlock}, meta: Meta{Domain: "IN.test."}, want: "block", calls: 1},
		{name: "任一地址命中即算", rules: []RawRule{cidrBlock}, meta: Meta{Domain: "second.test"}, want: "block", calls: 1},
		{name: "IPv6 网段", rules: []RawRule{cidrBlock}, meta: Meta{Domain: "v6.test"}, want: "block", calls: 1},
		{name: "v4 映射地址按 v4 比", rules: []RawRule{cidrBlock}, meta: Meta{Domain: "mapped.test"}, want: "block", calls: 1},
		{name: "不在网段", rules: []RawRule{cidrBlock}, meta: Meta{Domain: "out.test"}, want: "direct", calls: 1},
		{name: "解析失败：不命中，落到最终出站", rules: []RawRule{cidrBlock}, meta: Meta{Domain: "nxdomain.test"}, want: "direct", calls: 1},
		{name: "解析失败：接着比后面的规则", rules: []RawRule{cidrBlock, portRelay}, meta: Meta{Domain: "nxdomain.test", Port: 8443}, want: "relay", calls: 1},
		{name: "规则集的网段条目同样按需解析", rules: []RawRule{geoRelay}, meta: Meta{Domain: "us.test"}, want: "relay", calls: 1},
		{name: "规则集的网段条目不命中", rules: []RawRule{geoRelay}, meta: Meta{Domain: "out.test"}, want: "direct", calls: 1},
		{name: "规则集的域名条目先命中：不解析", rules: []RawRule{mixedRelay}, meta: Meta{Domain: "x.safe.test"}, want: "relay", calls: 0},
		{name: "规则集的域名条目不中再比网段", rules: []RawRule{mixedRelay}, meta: Meta{Domain: "us.test"}, want: "relay", calls: 1},
		{name: "规则集与 ip_cidr 只解析一次", rules: []RawRule{geoRelay, cidrBlock}, meta: Meta{Domain: "in.test"}, want: "block", calls: 1},
		{name: "规则集的目标本身是 IP：不解析", rules: []RawRule{geoRelay}, meta: Meta{IP: netip.MustParseAddr("8.8.8.8"), Domain: "out.test"}, want: "relay", calls: 0},
		{name: "前面的域名规则先命中：不解析", rules: []RawRule{suffixDirect, cidrBlock}, meta: Meta{Domain: "x.safe.test"}, want: "direct", calls: 0},
		{name: "前面的端口规则先命中：不解析", rules: []RawRule{portRelay, cidrBlock}, meta: Meta{Domain: "in.test", Port: 8443}, want: "relay", calls: 0},
		{name: "没有 IP 类规则：不解析", rules: []RawRule{suffixDirect, portRelay}, meta: Meta{Domain: "in.test"}, want: "direct", calls: 0},
		{name: "目标本身是 IP：不解析", rules: []RawRule{cidrBlock}, meta: Meta{IP: netip.MustParseAddr("10.0.0.1"), Domain: "out.test"}, want: "block", calls: 0},
		{name: "同一条规则里端口不符：IP 条件不必比", rules: []RawRule{{Matcher: map[string]any{"port": 22, "ip_cidr": "10.0.0.0/8"}, OutboundTag: "block"}}, meta: Meta{Domain: "in.test", Port: 443}, want: "direct", calls: 0},
		{name: "泛解析域名绕不过 IP 段", rules: []RawRule{cidrBlock}, meta: Meta{Domain: "10.0.0.1.test"}, want: "block", calls: 1},
		{name: "没有解析器：同改前，域名目标不比 IP 类规则", rules: []RawRule{cidrBlock}, meta: Meta{Domain: "nip.test"}, noResolve: true, want: "direct"},
		{name: "没有解析器：规则集的网段条目也不比", rules: []RawRule{geoRelay}, meta: Meta{Domain: "us.test"}, noResolve: true, want: "direct"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, _, err := Compile(tc.rules, map[string]bool{"direct": true, "block": true, "relay": true}, "direct", sets)
			if err != nil {
				t.Fatal(err)
			}
			r := &countingResolve{table: table}
			m := tc.meta
			if !tc.noResolve {
				m.ResolveIP = r.fn
			}
			if got := e.Match(m); got != tc.want {
				t.Fatalf("得到 %s，期望 %s", got, tc.want)
			}
			if r.calls != tc.calls {
				t.Fatalf("解析了 %d 次（%v），期望 %d 次", r.calls, r.hosts, tc.calls)
			}
		})
	}
}

// ResolvesDomains 决定数据面装不装按需解析：手写的 ip_cidr、引用了带网段条目的规则集都算；只有域名类条件、
// 规则集里只有域名条目都不算。漏算的话这些规则对域名目标又退回「不比」。
func TestEngineResolvesDomains(t *testing.T) {
	sets := map[string]*RuleSet{
		"geoip-us":   mustRuleSet(t, `{"ip_cidr":["8.8.8.0/24"]}`),
		"geosite-ad": mustRuleSet(t, `{"domain_suffix":["ads.test"]}`),
	}
	for _, tc := range []struct {
		name    string
		matcher map[string]any
		want    bool
	}{
		{"ip_cidr", map[string]any{"ip_cidr": "10.0.0.0/8"}, true},
		{"规则集有网段", map[string]any{"rule_set": "geoip-us"}, true},
		{"规则集只有域名", map[string]any{"rule_set": "geosite-ad"}, false},
		{"只有域名后缀", map[string]any{"domain_suffix": "safe.test"}, false},
		{"端口", map[string]any{"port": 443}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, _, err := Compile([]RawRule{{Matcher: tc.matcher, OutboundTag: "block"}}, map[string]bool{"direct": true, "block": true}, "direct", sets)
			if err != nil {
				t.Fatal(err)
			}
			if got := e.ResolvesDomains(); got != tc.want {
				t.Fatalf("ResolvesDomains=%v，期望 %v", got, tc.want)
			}
		})
	}
}

// Route 交回这次匹配的解析（Resolution），数据面据此只连分流判过的地址：命中的规则靠 IP 类条件满足时 Use 只留
// 满足它全部 IP 类条件的地址（规则自己的 ip_cidr 与规则集网段都要满足）；规则不看 IP、规则集靠域名条目命中、
// 走兜底时 Use 是全部；没解析时 Done 为假，出站照常自己解析。Use 错放成全部的话，「IP 段 → 直连」的白名单
// 会连到不在白名单里的地址。
func TestRouteResolutionUseMatchedAddrs(t *testing.T) {
	sets := map[string]*RuleSet{
		"geoip-us": mustRuleSet(t, `{"ip_cidr":["8.8.8.0/24","10.0.0.0/8"]}`),
		"mixed":    mustRuleSet(t, `{"domain_suffix":["safe.test"],"ip_cidr":["8.8.8.0/24"]}`),
	}
	table := map[string][]string{
		"multi.test":  {"203.0.113.9", "10.1.2.3", "2001:db8::7", "8.8.8.8"},
		"x.safe.test": {"203.0.113.9", "8.8.8.8"},
		"out.test":    {"203.0.113.9", "198.51.100.1"},
	}
	cidr := RawRule{Matcher: map[string]any{"ip_cidr": []any{"10.0.0.0/8", "2001:db8::/32"}}, OutboundTag: "relay"}
	cidrAndSet := RawRule{Matcher: map[string]any{"ip_cidr": "10.0.0.0/8", "rule_set": "geoip-us"}, OutboundTag: "relay"}
	geo := RawRule{Matcher: map[string]any{"rule_set": "geoip-us"}, OutboundTag: "relay"}
	mixed := RawRule{Matcher: map[string]any{"rule_set": "mixed"}, OutboundTag: "relay"}
	blockOut := RawRule{Matcher: map[string]any{"ip_cidr": "192.0.2.0/24"}, OutboundTag: "block"}
	port := RawRule{Matcher: map[string]any{"port": 8443}, OutboundTag: "relay"}
	cases := []struct {
		name string
		rule []RawRule
		meta Meta
		tag  string
		done bool
		use  []string
	}{
		{"ip_cidr：只留命中的", []RawRule{cidr}, Meta{Domain: "multi.test"}, "relay", true, []string{"10.1.2.3", "2001:db8::7"}},
		{"ip_cidr 与规则集：两样都满足的", []RawRule{cidrAndSet}, Meta{Domain: "multi.test"}, "relay", true, []string{"10.1.2.3"}},
		{"规则集网段：只留命中的", []RawRule{geo}, Meta{Domain: "multi.test"}, "relay", true, []string{"10.1.2.3", "8.8.8.8"}},
		{"规则集靠域名条目命中：全部", []RawRule{mixed}, Meta{Domain: "x.safe.test"}, "relay", false, nil},
		{"比过 IP 规则后落到兜底：全部", []RawRule{blockOut}, Meta{Domain: "out.test"}, "direct", true, []string{"203.0.113.9", "198.51.100.1"}},
		{"比过 IP 规则后命中端口规则：全部", []RawRule{blockOut, port}, Meta{Domain: "out.test", Port: 8443}, "relay", true, []string{"203.0.113.9", "198.51.100.1"}},
		{"前面的 IP 规则解析过没中，后面靠规则集域名条目命中：全部", []RawRule{blockOut, mixed}, Meta{Domain: "x.safe.test"}, "relay", true, []string{"203.0.113.9", "8.8.8.8"}},
		{"没比到 IP 规则：没解析", []RawRule{port, cidr}, Meta{Domain: "multi.test", Port: 8443}, "relay", false, nil},
		{"目标是 IP：没解析", []RawRule{cidr}, Meta{IP: netip.MustParseAddr("10.0.0.1"), Domain: "multi.test"}, "relay", false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, _, err := Compile(tc.rule, map[string]bool{"direct": true, "block": true, "relay": true}, "direct", sets)
			if err != nil {
				t.Fatal(err)
			}
			m := tc.meta
			m.ResolveIP = (&countingResolve{table: table}).fn
			tag, _, res := e.Route(m)
			if tag != tc.tag || res.Done != tc.done {
				t.Fatalf("tag=%s done=%v，期望 %s %v", tag, res.Done, tc.tag, tc.done)
			}
			var use []string
			for _, a := range res.Use {
				use = append(use, a.String())
			}
			if fmt.Sprint(use) != fmt.Sprint(tc.use) {
				t.Fatalf("Use=%v，期望 %v", use, tc.use)
			}
			if tc.done && len(res.All) != len(table[tc.meta.Domain]) {
				t.Fatalf("All=%v，应是解析出的全部", res.All)
			}
		})
	}
}

// 「域名」字段里写的是 IP 字面量（带或不带方括号、带 zone）时按 IP 比：否则 [::1]、::1%lo 写进域名字段就绕过「IP 段 →
// 拦截」（出站拨号时 sing 的地址解析会去掉方括号、照样连到这个 IP）。字面量就是它自己的地址，不问解析器。
func TestIPLiteralInDomainMatchesIPRules(t *testing.T) {
	e, _, err := Compile([]RawRule{{Matcher: map[string]any{"ip_cidr": []any{"127.0.0.0/8", "::1/128"}}, OutboundTag: "block"}},
		map[string]bool{"direct": true, "block": true}, "direct", nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &countingResolve{}
	for _, d := range []string{"[::1]", "::1", "127.0.0.1", "[127.0.0.1]", "127.0.0.1.", "::1%lo", "[::1%lo]", "::1%0"} {
		if got := e.Match(Meta{Domain: d, ResolveIP: r.fn}); got != "block" {
			t.Fatalf("域名字段 %q 得到 %s，应按 IP 命中拦截", d, got)
		}
	}
	if r.calls != 0 {
		t.Fatalf("IP 字面量问了解析器 %d 次（%v），应为 0", r.calls, r.hosts)
	}
	// 目标本身就是带 zone 的 IP（协议把 IP 字面量解析成了地址）：去掉 zone 再比，绕不过网段。
	for _, ip := range []string{"::1%lo", "::1%0"} {
		if got := e.Match(Meta{IP: netip.MustParseAddr(ip)}); got != "block" {
			t.Fatalf("目标 IP %s 得到 %s，应按地址命中拦截", ip, got)
		}
	}
	pub, _, err := Compile([]RawRule{{Matcher: map[string]any{"ip_cidr": "2001:db8::/32"}, OutboundTag: "block"}},
		map[string]bool{"direct": true, "block": true}, "direct", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := pub.Match(Meta{Domain: "2001:db8::1%eth0", ResolveIP: r.fn}); got != "block" {
		t.Fatalf("2001:db8::1%%eth0 得到 %s，应命中 2001:db8::/32", got)
	}
	for _, d := range []string{"127.0.0.1.test", "localhost", "a1", "1"} {
		if got := e.Match(Meta{Domain: d, ResolveIP: r.fn}); got != "direct" {
			t.Fatalf("域名 %q 得到 %s，不该当 IP", d, got)
		}
	}
}
