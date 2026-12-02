package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/aegispanel/aegis/internal/pkg/geosite"
)

// geoSiteDat 造一份 dlc.dat：extra 个占位分类（凑规模下限）加 google（后缀、完整域名带 @cn、关键字、正则）与 regexonly（只有正则）。
func geoSiteDat(extra int) []byte {
	type dom struct {
		typ   uint64
		value string
		attr  string
	}
	site := func(name string, ds ...dom) []byte {
		var b []byte
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, name)
		for _, d := range ds {
			var db []byte
			db = protowire.AppendTag(db, 1, protowire.VarintType)
			db = protowire.AppendVarint(db, d.typ)
			db = protowire.AppendTag(db, 2, protowire.BytesType)
			db = protowire.AppendString(db, d.value)
			if d.attr != "" {
				var ab []byte
				ab = protowire.AppendTag(ab, 1, protowire.BytesType)
				ab = protowire.AppendString(ab, d.attr)
				db = protowire.AppendTag(db, 3, protowire.BytesType)
				db = protowire.AppendBytes(db, ab)
			}
			b = protowire.AppendTag(b, 2, protowire.BytesType)
			b = protowire.AppendBytes(b, db)
		}
		return b
	}
	var out []byte
	add := func(s []byte) {
		out = protowire.AppendTag(out, 1, protowire.BytesType)
		out = protowire.AppendBytes(out, s)
	}
	add(site("GOOGLE", dom{2, "google.com", ""}, dom{3, "www.google.cn", "cn"}, dom{0, "googleapis", ""}, dom{1, `^g\d+$`, ""}))
	add(site("REGEXONLY", dom{1, `^x$`, ""}))
	for i := 0; i < extra; i++ {
		add(site(fmt.Sprintf("filler-%d", i), dom{2, fmt.Sprintf("f%d.example", i), ""}))
	}
	return out
}

func loadGeoSite(t *testing.T, s *Service, dat []byte, sha string) {
	t.Helper()
	l, err := geosite.Parse(dat)
	if err != nil {
		t.Fatal(err)
	}
	s.geoSite.sha, s.geoSite.list = sha, l
}

func TestGeoSiteRuleSet(t *testing.T) {
	s := &Service{}
	if _, err := s.geoSiteRuleSet("google"); err == nil || !strings.Contains(err.Error(), "还没有 geosite 数据") {
		t.Fatalf("没数据应报错：%v", err)
	}
	loadGeoSite(t, s, geoSiteDat(0), "v1")
	d, err := s.geoSiteRuleSet("google")
	if err != nil {
		t.Fatal(err)
	}
	var body map[string][]string
	if err := json.Unmarshal(d.Content, &body); err != nil {
		t.Fatal(err)
	}
	if strings.Join(body["domain_suffix"], ",") != "google.com" || strings.Join(body["domain"], ",") != "www.google.cn" || strings.Join(body["domain_keyword"], ",") != "googleapis" {
		t.Fatalf("内容不对：%s", d.Content)
	}
	if _, ok := body["ip_cidr"]; ok {
		t.Fatal("geosite 规则集不应有 ip_cidr")
	}
	cn, err := s.geoSiteRuleSet("google@cn")
	if err != nil || cn.SHA256 == d.SHA256 || !strings.Contains(string(cn.Content), "www.google.cn") || strings.Contains(string(cn.Content), `"google.com"`) {
		t.Fatalf("@cn 只应留带属性的条目：%s %v", cn.Content, err)
	}
	if _, err := s.geoSiteRuleSet("nope"); err == nil || !strings.Contains(err.Error(), "没有分类") {
		t.Fatalf("不存在的分类应报错：%v", err)
	}
	if _, err := s.geoSiteRuleSet("regexonly"); err == nil || !strings.Contains(err.Error(), "没有可用条目") {
		t.Fatalf("只有正则的分类应报错：%v", err)
	}
	// 同一版本命中缓存（同一份内容）；换数据版本后重算
	again, _ := s.geoSiteRuleSet("google")
	if &again.Content[0] != &d.Content[0] {
		t.Fatal("同一版本应命中缓存")
	}
	loadGeoSite(t, s, geoSiteDat(0), "v2")
	if v2, _ := s.geoSiteRuleSet("google"); &v2.Content[0] == &d.Content[0] || v2.SHA256 != d.SHA256 {
		t.Fatal("换版本应重算（内容相同摘要相同）")
	}
}

// geoip 与 geosite 写在同一条规则里：合成一个 rule_set，两个规则集都挂上。
func TestWithRuleSetsGeoSiteAndGeoIP(t *testing.T) {
	s := &Service{}
	loadGeoSite(t, s, geoSiteDat(0), "v1")
	doc := geoDoc(t, `{"geosite":["Google"],"geoip":"private"}`)
	out, err := withRuleSets(doc, s.resolveRuleSet)
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Routes []struct {
			Matcher map[string]any `json:"matcher"`
		} `json:"routes"`
		RuleSets map[string]string `json:"rule_sets"`
	}
	if err := json.Unmarshal(out.JSON, &m); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprint(m.Routes[0].Matcher["rule_set"])
	if got != "[geoip-private geosite-google]" || len(m.RuleSets) != 2 || len(out.RuleSets) != 2 {
		t.Fatalf("改写不对：rule_set=%s rule_sets=%v 内容 %d 份", got, m.RuleSets, len(out.RuleSets))
	}
	if _, left := m.Routes[0].Matcher["geosite"]; left {
		t.Fatal("geosite 键应被删掉")
	}
	// 分类不存在：只跳过这个节点（普通错误，不是暂缓）
	if _, err := withRuleSets(geoDoc(t, `{"geosite":"nope"}`), s.resolveRuleSet); err == nil || strings.Contains(err.Error(), "准备中") {
		t.Fatalf("应是普通错误：%v", err)
	}
}

func TestValidGeoSiteValue(t *testing.T) {
	for _, v := range []string{"google", "CN", "geolocation-!cn", "category-ads-all", "google@cn", "tld-cn", "a_b.c"} {
		if !validGeoSiteValue(v) {
			t.Errorf("%q 应合法", v)
		}
	}
	for _, v := range []string{"", "-x", ".x", "a b", "google@", "@cn", "a@b@c", "中文", strings.Repeat("a", 65), "x/y"} {
		if validGeoSiteValue(v) {
			t.Errorf("%q 应不合法", v)
		}
	}
	if err := validateMatcherValue("geosite", []any{"google", "bad value"}); err == nil {
		t.Fatal("坏值应被拒绝")
	}
}

// 生产缺省客户端要能跟 GitHub 的 302（11-17 上线后线上一直「取校验和: 数据源返回 HTTP 302」），但只跟 https、有次数上限。
func TestGeoSiteDefaultClientFollowsHTTPSRedirect(t *testing.T) {
	var g geoSiteRT
	_, c := g.client()
	if c.CheckRedirect == nil {
		t.Fatal("缺省客户端没有跳转策略")
	}
	req := func(raw string) *http.Request {
		r, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := []*http.Request{req(geoSiteDatURL)}
	if err := c.CheckRedirect(req("https://release-assets.githubusercontent.com/x/dlc.dat"), first); err != nil {
		t.Fatalf("https 跳转应放行: %v", err)
	}
	if err := c.CheckRedirect(req("http://example.com/dlc.dat"), first); err == nil {
		t.Fatal("跳到 http 应拒绝")
	}
	many := make([]*http.Request, geoSiteMaxRedirects)
	for i := range many {
		many[i] = req(geoSiteDatURL)
	}
	if err := c.CheckRedirect(req("https://example.com/dlc.dat"), many); err == nil {
		t.Fatal("超过次数上限应拒绝")
	}
}
