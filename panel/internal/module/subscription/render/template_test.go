package render

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

type singboxTemplateDoc struct {
	DNS struct {
		Servers  []map[string]any `json:"servers"`
		Rules    []map[string]any `json:"rules"`
		Final    string           `json:"final"`
		Strategy string           `json:"strategy"`
	} `json:"dns"`
	HTTPClients []map[string]any `json:"http_clients"`
	Inbounds    []map[string]any `json:"inbounds"`
	Outbounds   []map[string]any `json:"outbounds"`
	Route       struct {
		Rules                 []map[string]any `json:"rules"`
		RuleSet               []map[string]any `json:"rule_set"`
		Final                 string           `json:"final"`
		AutoDetectInterface   bool             `json:"auto_detect_interface"`
		DefaultDomainResolver struct {
			Server   string `json:"server"`
			Strategy string `json:"strategy"`
		} `json:"default_domain_resolver"`
		DefaultHTTPClient string `json:"default_http_client"`
	} `json:"route"`
	Experimental struct {
		CacheFile struct {
			Enabled bool `json:"enabled"`
		} `json:"cache_file"`
	} `json:"experimental"`
}

func renderSingboxDoc(t *testing.T, nodes []Node, opt Options) (singboxTemplateDoc, string) {
	t.Helper()
	return renderSingboxDocFor(t, nodes, "", opt)
}

func renderSingboxDocFor(t *testing.T, nodes []Node, ua string, opt Options) (singboxTemplateDoc, string) {
	t.Helper()
	body, _, _ := renderPlain(FormatSingbox, nodes, fixtureUUID, ua, opt)
	var doc singboxTemplateDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatalf("invalid sing-box JSON: %v\n%s", err, body)
	}
	return doc, string(body)
}

// 引用必须指向存在的东西：出站 tag（路由、DNS detour、规则集下载）、DNS 服务器 tag、规则集 tag。
// 任何一处悬空，sing-box 启动失败，整份订阅一起失效。
func assertSingboxReferencesResolve(t *testing.T, doc singboxTemplateDoc, body string) {
	t.Helper()
	outbounds := map[string]bool{}
	for _, o := range doc.Outbounds {
		outbounds[o["tag"].(string)] = true
	}
	servers := map[string]bool{}
	for _, s := range doc.DNS.Servers {
		servers[s["tag"].(string)] = true
		if d, ok := s["detour"].(string); ok && !outbounds[d] {
			t.Fatalf("dns server %v detours to missing outbound %q\n%s", s["tag"], d, body)
		}
	}
	clients := map[string]bool{}
	for _, c := range doc.HTTPClients {
		clients[c["tag"].(string)] = true
		if d, ok := c["detour"].(string); ok && !outbounds[d] {
			t.Fatalf("http client %v detours to missing outbound %q\n%s", c["tag"], d, body)
		}
	}
	if c := doc.Route.DefaultHTTPClient; c != "" && !clients[c] {
		t.Fatalf("default http client %q missing\n%s", c, body)
	}
	sets := map[string]bool{}
	for _, rs := range doc.Route.RuleSet {
		sets[rs["tag"].(string)] = true
		if d, ok := rs["download_detour"].(string); ok && !outbounds[d] {
			t.Fatalf("rule-set %v downloads via missing outbound %q\n%s", rs["tag"], d, body)
		}
	}
	checkSets := func(rule map[string]any) {
		if raw, ok := rule["rule_set"].([]any); ok {
			for _, tag := range raw {
				if !sets[tag.(string)] {
					t.Fatalf("rule references missing rule-set %q\n%s", tag, body)
				}
			}
		}
	}
	for _, r := range doc.DNS.Rules {
		checkSets(r)
		if s, ok := r["server"].(string); ok && !servers[s] {
			t.Fatalf("dns rule routes to missing server %q\n%s", s, body)
		}
	}
	for _, r := range doc.Route.Rules {
		checkSets(r)
		if o, ok := r["outbound"].(string); ok && !outbounds[o] {
			t.Fatalf("route rule routes to missing outbound %q\n%s", o, body)
		}
	}
	if !outbounds[doc.Route.Final] || !servers[doc.DNS.Final] || !servers[doc.Route.DefaultDomainResolver.Server] {
		t.Fatalf("final / resolver dangling: route=%q dns=%q resolver=%q\n%s",
			doc.Route.Final, doc.DNS.Final, doc.Route.DefaultDomainResolver, body)
	}
}

// sing-box 订阅附带 TUN、DNS 国内外分流与基础路由（用户 2026-10-07 定）：官方客户端把订阅当整份
// 配置跑，缺了入站不接管流量、缺了 DNS 段国外域名被污染。
func TestSingboxTemplateCarriesTunDNSAndRoutes(t *testing.T) {
	opt := Options{Singbox: SingboxTemplate{}}
	doc, body := renderSingboxDoc(t, loadGroup(t, groupForm), opt)

	if len(doc.Inbounds) != 1 || doc.Inbounds[0]["type"] != "tun" || doc.Inbounds[0]["auto_route"] != true ||
		doc.Inbounds[0]["strict_route"] != true {
		t.Fatalf("want exactly one auto-route TUN inbound: %v", doc.Inbounds)
	}
	if doc.Route.Final != "节点选择" || !doc.Route.AutoDetectInterface || doc.Route.DefaultDomainResolver.Server != "dns-direct" {
		t.Fatalf("route frame = final %q auto_detect %v resolver %q", doc.Route.Final, doc.Route.AutoDetectInterface, doc.Route.DefaultDomainResolver)
	}
	assertRoutes := func(doc singboxTemplateDoc, wantAction string, wantOutbound any) {
		t.Helper()
		want := []string{"sniff", "hijack-dns", "private", "apple-push", "download", "browser", "claude-domain", "claude-suffix", "claude-cidr", "antigravity-keyword", "antigravity-domain", "antigravity-wildcard", "cn"}
		var got []string
		for _, r := range doc.Route.Rules {
			claude := r["action"] == wantAction && r["outbound"] == wantOutbound
			// Antigravity 的精确域名规则按内容认，免得全是香港节点时（两组都 reject）被当成 Claude 的
			agDomain := slices.Contains(anyStrings(r["domain"]), "cloudcode-pa.googleapis.com")
			claude = claude && !agDomain
			switch {
			case r["action"] == "sniff":
				got = append(got, "sniff")
			case r["action"] == "hijack-dns" && r["protocol"] == "dns":
				got = append(got, "hijack-dns")
			case r["ip_is_private"] == true && r["outbound"] == "direct":
				got = append(got, "private")
			case r["outbound"] == "direct" && strings.Join(anyStrings(r["domain_suffix"]), ",") == "push.apple.com" && r["ip_cidr"] != nil:
				got = append(got, "apple-push")
			case r["outbound"] == "节点选择" && strings.Join(anyStrings(r["domain"]), ",") == "downloads.claude.ai":
				got = append(got, "download")
			case r["outbound"] == "节点选择" && r["process_path_regex"] != nil && strings.Join(anyStrings(r["domain_suffix"]), ",") == "claude.com":
				got = append(got, "browser")
			case claude && r["domain"] != nil:
				got = append(got, "claude-domain")
			case claude && r["domain_suffix"] != nil:
				got = append(got, "claude-suffix")
			case claude && r["ip_cidr"] != nil:
				got = append(got, "claude-cidr")
			case r["action"] == "route" && r["outbound"] == antigravityGroup && r["domain_keyword"] != nil,
				r["action"] == "reject" && r["domain_keyword"] != nil:
				got = append(got, "antigravity-keyword")
			case agDomain && (r["action"] == "route" && r["outbound"] == antigravityGroup || r["action"] == "reject"):
				got = append(got, "antigravity-domain")
			case r["action"] == "route" && r["outbound"] == antigravityGroup && r["domain_regex"] != nil,
				r["action"] == "reject" && r["domain_regex"] != nil:
				got = append(got, "antigravity-wildcard")
			case r["outbound"] == "direct" && strings.Contains(strings.Join(anyStrings(r["rule_set"]), ","), "geosite-cn,geoip-cn"):
				got = append(got, "cn")
			default:
				got = append(got, "?")
			}
		}
		if strings.Join(got, ">") != strings.Join(want, ">") {
			t.Fatalf("Claude action=%s outbound=%v: route rules = %v, want %v\nrules: %v", wantAction, wantOutbound, got, want, doc.Route.Rules)
		}
	}
	assertRoutes(doc, "route", "Claude")
	hkNodes := loadGroup(t, groupForm)
	for i := range hkNodes {
		hkNodes[i].CountryCode = "HK"
	}
	hkDoc, _ := renderSingboxDoc(t, hkNodes, opt)
	assertRoutes(hkDoc, "reject", nil)
	// DNS：国内域名走国内 DoH 直连，其余走境外 DoH 经代理
	if doc.DNS.Final != "dns-remote" || len(doc.DNS.Rules) != 1 || doc.DNS.Rules[0]["server"] != "dns-direct" {
		t.Fatalf("dns split = final %q rules %v", doc.DNS.Final, doc.DNS.Rules)
	}
	for _, s := range doc.DNS.Servers {
		if s["tag"] == "dns-remote" && s["detour"] != "节点选择" {
			t.Fatalf("remote DNS must go through the proxy: %v", s)
		}
		if s["tag"] == "dns-direct" && s["detour"] != nil {
			t.Fatalf("domestic DNS must be direct: %v", s)
		}
	}
	// 规则集：缺省 SagerNet 公开地址、二进制格式、经第一个真实节点下载（认不出内核版本时用
	// download_detour）；没开广告拦截就没有广告规则集
	urls := map[string]string{}
	via := singboxRuleSetExit(t, doc)
	for _, rs := range doc.Route.RuleSet {
		if rs["type"] != "remote" || rs["format"] != "binary" || rs["download_detour"] != via {
			t.Fatalf("rule-set shape: %v", rs)
		}
		urls[rs["tag"].(string)] = rs["url"].(string)
	}
	if len(urls) != 2 || urls["geosite-cn"] != DefaultSingboxGeositeURLPrefix+"geosite-cn.srs" ||
		urls["geoip-cn"] != DefaultSingboxGeoIPURLPrefix+"geoip-cn.srs" {
		t.Fatalf("default rule-sets = %v", urls)
	}
	if !doc.Experimental.CacheFile.Enabled {
		t.Fatal("cache_file must be on so rule-sets are not re-downloaded on every start")
	}
	// 1.11 起移除的写法不能回来
	for _, removed := range []string{`"geoip":`, `"geosite":`, `"type": "block"`, `"type": "dns"`, `"inet4_address"`} {
		if strings.Contains(body, removed) {
			t.Fatalf("removed sing-box field %s returned", removed)
		}
	}
	assertSingboxReferencesResolve(t, doc, body)
}

// 规则集地址可配置（镜像）；广告拦截可选，开了之后 DNS 与路由两处都拦，且排在国内直连之前。
func TestSingboxTemplateConfigurableRuleSetsAndAds(t *testing.T) {
	opt := Options{Singbox: SingboxTemplate{
		GeositeURLPrefix: "https://mirror.example.test/geosite/",
		GeoIPURLPrefix:   "https://mirror.example.test/geoip/",
		BlockAds:         true,
	}}
	doc, body := renderSingboxDoc(t, loadGroup(t, groupForm), opt)
	urls := map[string]string{}
	for _, rs := range doc.Route.RuleSet {
		urls[rs["tag"].(string)] = rs["url"].(string)
	}
	if urls["geosite-cn"] != "https://mirror.example.test/geosite/geosite-cn.srs" ||
		urls["geoip-cn"] != "https://mirror.example.test/geoip/geoip-cn.srs" ||
		urls["geosite-category-ads-all"] != "https://mirror.example.test/geosite/geosite-category-ads-all.srs" {
		t.Fatalf("configured rule-sets = %v", urls)
	}
	adsAt, cnAt := -1, -1
	for i, r := range doc.Route.Rules {
		sets := strings.Join(anyStrings(r["rule_set"]), ",")
		if sets == "geosite-category-ads-all" && r["action"] == "reject" {
			adsAt = i
		}
		if strings.HasPrefix(sets, "geosite-cn") {
			cnAt = i
		}
	}
	if adsAt < 0 || cnAt < 0 || adsAt > cnAt {
		t.Fatalf("ad blocking must reject before the domestic rule: ads=%d cn=%d\n%s", adsAt, cnAt, body)
	}
	if len(doc.DNS.Rules) != 2 || doc.DNS.Rules[0]["action"] != "reject" {
		t.Fatalf("dns must reject ad domains first: %v", doc.DNS.Rules)
	}
	assertSingboxReferencesResolve(t, doc, body)
}

// 没有节点时整份配置仍要能起：境外 DNS 与规则集下载直连，不指向不存在的「节点选择」。
func TestSingboxTemplateWithoutNodes(t *testing.T) {
	opt := Options{Singbox: SingboxTemplate{BlockAds: true}}
	doc, body := renderSingboxDoc(t, nil, opt)
	if doc.Route.Final != "direct" {
		t.Fatalf("empty subscription final = %q", doc.Route.Final)
	}
	assertSingboxReferencesResolve(t, doc, body)
}

// singboxRuleSetExit 是规则集该走的出口：节点选择里的第一个出站，而且它得是节点本身，不是组
// （不跟用户手选走，也没有 urltest，xiaobai 12-21 定，见 singbox_template.go 文件头）。
func singboxRuleSetExit(t *testing.T, doc singboxTemplateDoc) string {
	t.Helper()
	types := map[string]any{}
	var first string
	for _, o := range doc.Outbounds {
		types[o["tag"].(string)] = o["type"]
		if o["tag"] == "节点选择" {
			first = anyStrings(o["outbounds"])[0]
		}
	}
	switch types[first] {
	case nil, "selector", "urltest", "direct":
		t.Fatalf("节点选择的第一个 %q 应是真实节点，类型是 %v", first, types[first])
	}
	return first
}

func anyStrings(v any) []string {
	raw, _ := v.([]any)
	out := make([]string, 0, len(raw))
	for _, x := range raw {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// 规则集下载出口按内核版本分两种写法（singbox_template.go 文件头）：1.14 起给 http_clients，
// 不再写已弃用的 download_detour；1.13 及以前与认不出版本的给 download_detour（新字段旧内核整份拒载）。
func TestSingboxRuleSetDownloadDialect(t *testing.T) {
	opt := Options{Singbox: SingboxTemplate{BlockAds: true}}
	cases := []struct {
		ua      string
		modern  bool
		comment string
	}{
		{"SFA/1.14.2 (614; sing-box 1.14.2; language zh_CN)", true, "Android 官方客户端 1.14"},
		{"SFI/1.15.0 (1; sing-box 1.15.0-beta.1; language en)", true, "iOS 1.15 预览版"},
		{"sing-box/2.0.0", true, "大版本"},
		{"SFM/1.13.14 (1; sing-box 1.13.14; language zh_CN)", false, "1.13"},
		{"SFA/1.9.0 (1; sing-box 1.9.0)", false, "1.9"},
		{"Hiddify/2.5 (sing-box)", false, "没有版本号"},
		{"", false, "空 UA"},
		{"clash-verge/v2.0", false, "不是 sing-box"},
	}
	for _, c := range cases {
		doc, body := renderSingboxDocFor(t, loadGroup(t, groupForm), c.ua, opt)
		if strings.Contains(body, `"download_detour"`) == c.modern {
			t.Fatalf("%s (%q): download_detour present=%v, want %v\n%s", c.comment, c.ua, !c.modern, !c.modern, body)
		}
		if c.modern {
			if len(doc.HTTPClients) != 1 || doc.HTTPClients[0]["detour"] != singboxRuleSetExit(t, doc) ||
				doc.Route.DefaultHTTPClient != doc.HTTPClients[0]["tag"] {
				t.Fatalf("%s: rule-sets must download via an http client through the first real node: %v / %q",
					c.comment, doc.HTTPClients, doc.Route.DefaultHTTPClient)
			}
		} else if len(doc.HTTPClients) != 0 || doc.Route.DefaultHTTPClient != "" {
			t.Fatalf("%s: old cores reject http_clients\n%s", c.comment, body)
		}
		assertSingboxReferencesResolve(t, doc, body)
	}
	// 没有节点：两种写法都直连下载，不指向不存在的出站
	for _, ua := range []string{"", "SFA/1.14.2 (614; sing-box 1.14.2; language zh_CN)"} {
		doc, body := renderSingboxDocFor(t, nil, ua, opt)
		if strings.Contains(body, "自动选择") {
			t.Fatalf("empty subscription must not reference 自动选择\n%s", body)
		}
		assertSingboxReferencesResolve(t, doc, body)
	}
}

// TUN 带 IPv6 地址（不让双栈网络的 IPv6 绕过代理），DNS 全局只答 IPv4，节点地址的解析单独
// prefer_ipv4（node-e2e 2026-10-08：IPv4-only 节点上有 AAAA 的站点连不上）。
func TestSingboxTemplateIPv4OnlyAnswersKeepTunIPv6(t *testing.T) {
	opt := Options{Singbox: SingboxTemplate{}}
	doc, body := renderSingboxDoc(t, loadGroup(t, groupForm), opt)
	addrs := anyStrings(doc.Inbounds[0]["address"])
	if len(addrs) != 2 || !strings.Contains(addrs[1], ":") {
		t.Fatalf("TUN must keep an IPv6 address so IPv6 traffic is captured: %v", addrs)
	}
	if doc.DNS.Strategy != "ipv4_only" {
		t.Fatalf("dns strategy = %q, want ipv4_only\n%s", doc.DNS.Strategy, body)
	}
	if doc.Route.DefaultDomainResolver.Strategy != "prefer_ipv4" {
		t.Fatalf("node address resolution must not inherit ipv4_only: %+v", doc.Route.DefaultDomainResolver)
	}
}

// 前缀前后的空白去掉；空串或全空白用缺省前缀。
func TestSingboxTemplateTrimsAndDefaultsPrefixes(t *testing.T) {
	urlsOf := func(opt Options) map[string]string {
		doc, _ := renderSingboxDoc(t, loadGroup(t, groupForm), opt)
		urls := map[string]string{}
		for _, rs := range doc.Route.RuleSet {
			urls[rs["tag"].(string)] = rs["url"].(string)
		}
		return urls
	}
	trimmed := urlsOf(Options{Singbox: SingboxTemplate{
		GeositeURLPrefix: "  https://mirror.example.test/geosite/\t",
		GeoIPURLPrefix:   "\nhttps://mirror.example.test/geoip/ ",
	}})
	if trimmed["geosite-cn"] != "https://mirror.example.test/geosite/geosite-cn.srs" ||
		trimmed["geoip-cn"] != "https://mirror.example.test/geoip/geoip-cn.srs" {
		t.Fatalf("prefixes not trimmed: %v", trimmed)
	}
	for _, blank := range []string{"", "   "} {
		urls := urlsOf(Options{Singbox: SingboxTemplate{GeositeURLPrefix: blank, GeoIPURLPrefix: blank}})
		if urls["geosite-cn"] != DefaultSingboxGeositeURLPrefix+"geosite-cn.srs" ||
			urls["geoip-cn"] != DefaultSingboxGeoIPURLPrefix+"geoip-cn.srs" {
			t.Fatalf("blank prefix %q did not fall back to defaults: %v", blank, urls)
		}
	}
}
