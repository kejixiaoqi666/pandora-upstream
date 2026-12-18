package render

import (
	"strings"
	"testing"
)

const customMetaDNS = `enhanced-mode: fake-ip
fake-ip-range: 198.18.0.1/16
nameserver: ["https://223.5.5.5/dns-query#DIRECT"]
fallback-filter:
  geoip: true

  geoip-code: CN
proxy-server-nameserver: ["https://223.5.5.5/dns-query#DIRECT"]`

func clashMetaCustomDNSBody(t *testing.T, fakeIP bool, format Format, custom string) string {
	t.Helper()
	body, _, _ := RenderRequest(Request{
		Format:       format,
		Nodes:        sampleNodes(),
		ProxyUUID:    fixtureUUID,
		ClashFakeIP:  fakeIP,
		ClashMetaDNS: custom,
	})
	return string(body)
}

// 自定义 dns 段整段换掉内置 A/B（不管 fake-ip 开关），缩进两格放到 dns: 下，其余部分与模板 A 逐字相同。
func TestClashMetaCustomDNSReplacesCore(t *testing.T) {
	a := clashMetaFakeIPBody(t, false, FormatClash)
	for _, fakeIP := range []bool{false, true} {
		got := clashMetaCustomDNSBody(t, fakeIP, FormatClash, customMetaDNS)
		want := "dns:\n  enable: true\n  ipv6: true\n" + indentClashMetaDNS(customMetaDNS) + "\n"
		if !strings.Contains(got, want) {
			t.Fatalf("fakeIP=%v：dns 段不是自定义内容：\n%s", fakeIP, got)
		}
		if !strings.Contains(got, "    geoip: true\n\n    geoip-code: CN\n") {
			t.Fatal("嵌套键应再缩进两格，空行原样保留")
		}
		if strings.Contains(got, "redir-host") || strings.Contains(got, clashMetaForeignDoH) {
			t.Fatal("内置 A/B 的 dns 内容不应残留")
		}
		if strings.Replace(got, indentClashMetaDNS(customMetaDNS), clashMetaDNSCore, 1) != a {
			t.Fatal("除 dns 核心段外应与模板 A 逐字相同")
		}
	}
}

// 空串回到内置模板；其他格式不受影响。
func TestClashMetaCustomDNSScope(t *testing.T) {
	if clashMetaCustomDNSBody(t, true, FormatClash, "") != clashMetaFakeIPBody(t, true, FormatClash) {
		t.Fatal("空的自定义 dns 段应等同内置模板")
	}
	for _, f := range []Format{FormatClashPremium, FormatStash, FormatSingbox, FormatSurge} {
		if clashMetaCustomDNSBody(t, false, f, customMetaDNS) != clashMetaFakeIPBody(t, false, f) {
			t.Fatalf("%s 不应受自定义 dns 段影响", f)
		}
	}
}

// 改自定义 dns 段要换 ETag，否则客户端会拿 304 卡在旧配置。
func TestClashMetaCustomDNSChangesDigest(t *testing.T) {
	r := Request{Format: FormatClash, Nodes: sampleNodes(), ProxyUUID: fixtureUUID}
	before := ConfigDigest(r, nil, "", "t")
	r.ClashMetaDNS = customMetaDNS
	if ConfigDigest(r, nil, "", "t") == before {
		t.Fatal("自定义 dns 段变了，摘要应当跟着变")
	}
}
