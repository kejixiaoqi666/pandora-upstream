package render

import (
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// settings 规范后的写法：顶层块式映射，嵌套两格，可以有空行与流式值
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
		Covers:       map[string]string{"hk.example.com": "cover.example.com"},
		DoHURL:       "https://doh.example.com/dns-query",
	})
	return string(body)
}

// 整份订阅按 YAML 解析得通，dns 段是自定义内容加上面板自己写的键（填错一处全站 Clash Meta 订阅都加载不了）。
func TestClashMetaCustomDNSRendersValidYAML(t *testing.T) {
	for _, fakeIP := range []bool{false, true} {
		var doc struct {
			DNS     map[string]any `yaml:"dns"`
			Proxies []any          `yaml:"proxies"`
			Rules   []string       `yaml:"rules"`
		}
		body := clashMetaCustomDNSBody(t, fakeIP, FormatClash, customMetaDNS)
		if err := yaml.Unmarshal([]byte(body), &doc); err != nil {
			t.Fatalf("fakeIP=%v：整份订阅解析失败：%v", fakeIP, err)
		}
		d := doc.DNS
		if d["enable"] != true || d["ipv6"] != true || d["enhanced-mode"] != "fake-ip" || d["fake-ip-range"] != "198.18.0.1/16" {
			t.Fatalf("fakeIP=%v：dns 段不对：%v", fakeIP, d)
		}
		if ff, _ := d["fallback-filter"].(map[string]any); ff["geoip"] != true || ff["geoip-code"] != "CN" {
			t.Fatalf("嵌套键丢了：%v", d["fallback-filter"])
		}
		if d["proxy-server-nameserver-policy"] == nil || len(doc.Proxies) == 0 || len(doc.Rules) == 0 {
			t.Fatalf("面板生成的部分丢了：%v", d)
		}
		if strings.Contains(body, "redir-host") || strings.Contains(body, clashMetaForeignDoH) {
			t.Fatal("内置 A/B 的 dns 内容不应残留")
		}
	}
}

// 只换 dns 核心段：其余与模板 A 逐字相同；空串回到内置模板；其他格式不受影响；改了换 ETag。
func TestClashMetaCustomDNSScope(t *testing.T) {
	a := clashMetaCustomDNSBody(t, false, FormatClash, "")
	got := clashMetaCustomDNSBody(t, true, FormatClash, customMetaDNS)
	if strings.Replace(got, indentClashMetaDNS(customMetaDNS), clashMetaDNSCore, 1) != a {
		t.Fatal("除 dns 核心段外应与模板 A 逐字相同")
	}
	if !strings.Contains(a, clashMetaDNSCore) || !strings.Contains(clashMetaCustomDNSBody(t, true, FormatClash, ""), clashMetaFakeIPDNSCore) {
		t.Fatal("空的自定义 dns 段应按开关用内置 A/B")
	}
	for _, f := range []Format{FormatClashPremium, FormatStash, FormatSingbox, FormatSurge} {
		if clashMetaCustomDNSBody(t, false, f, customMetaDNS) != clashMetaCustomDNSBody(t, false, f, "") {
			t.Fatalf("%s 不应受自定义 dns 段影响", f)
		}
	}
	r := Request{Format: FormatClash, Nodes: sampleNodes(), ProxyUUID: fixtureUUID}
	before := ConfigDigest(r, nil, "", "t")
	r.ClashMetaDNS = customMetaDNS
	if ConfigDigest(r, nil, "", "t") == before {
		t.Fatal("自定义 dns 段变了，摘要应当跟着变，否则客户端拿 304 卡在旧配置")
	}
}
