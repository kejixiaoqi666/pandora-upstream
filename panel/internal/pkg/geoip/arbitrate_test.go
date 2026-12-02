package geoip

import (
	"net/netip"
	"strings"
	"testing"
)

func TestCountryKey(t *testing.T) {
	for in, want := range map[string]string{
		"美国加利福尼亚州": "US", "中国": "CN", "浙江省杭州市": "CN", "内蒙古呼和浩特市": "CN", "香港": "CN",
		"HK": "CN", "US": "US", "": "", "某某学校": "", "日本东京": "JP",
	} {
		if got := CountryKey(in); got != want {
			t.Errorf("CountryKey(%q)=%q 想要 %q", in, got, want)
		}
	}
}

// 多数 / 少数 / 平票各一条：用户 11-22 定的规则。
func TestArbitrateCountry(t *testing.T) {
	for _, c := range []struct{ name, qq, i2r, ext, want string }{
		{"其他库一致压过纯真", "CN", "US", "US", "US"},
		{"纯真与外部库一致压过 ip2region", "US", "CN", "US", "US"},
		{"三路都不同：平票以 ip2region 为准", "JP", "CN", "US", "CN"},
		{"纯真与 ip2region 平票：其他库为准", "CN", "US", "", "US"},
		{"只剩外部库与纯真平票：外部库为准", "CN", "", "US", "US"},
		{"只有纯真时用纯真", "JP", "", "", "JP"},
		{"全弃权", "", "", "", ""},
	} {
		if got := ArbitrateCountry(c.qq, c.i2r, c.ext).Key; got != c.want {
			t.Errorf("%s：得 %q 想要 %q", c.name, got, c.want)
		}
	}
}

type voteArea map[string]string

func (f voteArea) LookupArea(a netip.Addr) string { return f[a.String()] }

type voteExt map[string]ExtLocation

func (f voteExt) Lookup(a netip.Addr) ExtLocation { return f[a.String()] }
func (voteExt) Reload() bool                      { return false }
func (voteExt) Close()                            {}

// 阿里云美国段：ip2region 说中国，纯真与 DB-IP 说美国 → 改判美国，地区取外部库的，说明里有各路结论。
func TestResolverArbitrateOverridesMinority(t *testing.T) {
	a := netip.MustParseAddr("47.236.1.1")
	r := &Resolver{qq: voteArea{a.String(): "美国加利福尼亚州"},
		ext: voteExt{a.String(): {CountryCode: "US", Country: "美国", Region: "California", City: "San Jose"}}}
	got := r.arbitrate(a, Location{Country: "中国", Region: "上海", ISP: "阿里云"}, "CN")
	if got.Country != "美国" || got.Region != "California" || got.ISP != "阿里云" {
		t.Fatalf("应改判美国并保留运营商：%+v", got)
	}
	if !strings.Contains(got.CountryNote, "纯真:US") || !strings.Contains(got.CountryNote, "ip2region:CN") {
		t.Fatalf("说明应带各路结论：%q", got.CountryNote)
	}
	// 各路一致：不动、不留说明
	same := r.arbitrate(a, Location{Country: "美国", Region: "x"}, "US")
	if same.CountryNote != "" || same.Region != "x" {
		t.Fatalf("一致时不应改：%+v", same)
	}
	// 纯真独自反对 ip2region（外部库无结果）：平票以 ip2region 为准，不改
	solo := (&Resolver{qq: voteArea{a.String(): "美国"}}).arbitrate(a, Location{Country: "中国"}, "CN")
	if solo.Country != "中国" {
		t.Fatalf("平票应以其他库为准：%+v", solo)
	}
}
