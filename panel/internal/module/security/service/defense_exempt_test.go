package service

// 豁免前缀校验与比对的单元测试（不连库）。

import (
	"net/netip"
	"strings"
	"testing"

	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
)

func TestParseExemptionPrefix(t *testing.T) {
	ok := []struct{ in, want string }{
		{"203.0.113.0/24", "203.0.113.0/24"},
		{" 203.0.113.7 ", "203.0.113.7/32"},
		{"203.0.113.77/24", "203.0.113.0/24"}, // 主机位抹掉
		{"203.0.0.0/16", "203.0.0.0/16"},
		{"2001:db8:1::/48", "2001:db8:1::/48"},
		{"2001:db8:1:2::5", "2001:db8:1:2::5/128"},
		{"::ffff:203.0.113.9", "203.0.113.9/32"}, // v4 映射写法
	}
	for _, c := range ok {
		p, msg := parseExemptionPrefix(c.in)
		if msg != "" || p.String() != c.want {
			t.Errorf("%q → %v %q，应得 %s", c.in, p, msg, c.want)
		}
	}
	bad := []struct{ in, why string }{
		{"", "必填"},
		{"abc", "不是合法"},
		{"203.0.113.0/33", "不是合法"},
		{"203.0.0.0/15", "/16"},  // 太宽
		{"0.0.0.0/0", "/16"},     // 全网
		{"::/0", "/48"},          // 全网
		{"2001:db8::/47", "/48"}, // 太宽
		{"10.1.2.3", "公网"},       // 私网
		{"192.168.0.0/24", "公网"},
		{"127.0.0.1", "公网"},
		{"fe80::1", "公网"},
		{"224.0.0.1", "公网"},
	}
	for _, c := range bad {
		if _, msg := parseExemptionPrefix(c.in); msg == "" || !strings.Contains(msg, c.why) {
			t.Errorf("%q 应被拒绝（含 %q），得 %q", c.in, c.why, msg)
		}
	}
}

func TestSourcePrefixSameKeyAsDeviceKey(t *testing.T) {
	for _, s := range []string{"1.2.3.4", "::ffff:1.2.3.4", "2001:db8::1", "2001:db8:0:1:ffff::9"} {
		a := netip.MustParseAddr(s)
		p := sourcePrefix(a)
		want := usagesvc.DeviceKey(a)
		got := p.Addr().String()
		if p.Addr().Is6() {
			got = p.String()
		}
		if got != want {
			t.Errorf("%s：前缀 %s 与设备键 %s 口径不一致", s, got, want)
		}
	}
}

func TestExemptionSetMatchPriorityAndOverlap(t *testing.T) {
	set := exemptionSet{
		infra:  []netip.Prefix{netip.MustParsePrefix("198.51.100.7/32")},
		manual: []Exemption{{Prefix: netip.MustParsePrefix("203.0.113.0/24")}},
	}
	cases := []struct {
		p    string
		want ExemptionSource
	}{
		{"198.51.100.7/32", ExemptInfra},
		{"203.0.113.9/32", ExemptManual},
		{"203.0.113.0/24", ExemptManual},
		{"203.0.0.0/16", ExemptManual}, // 候选更宽，包含了豁免段：也算重叠
		{"192.0.2.2/32", ""},
		{"2001:db8::/64", ""},
	}
	for _, c := range cases {
		got, _, hit := set.match(netip.MustParsePrefix(c.p))
		if got != c.want || hit != (c.want != "") {
			t.Errorf("%s → %q %v，应得 %q", c.p, got, hit, c.want)
		}
	}
}
