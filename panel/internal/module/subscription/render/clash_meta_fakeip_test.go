package render

import (
	"strings"
	"testing"
)

func clashMetaFakeIPBody(t *testing.T, fakeIP bool, format Format) string {
	t.Helper()
	body, _, _ := RenderRequest(Request{
		Format:      format,
		Nodes:       sampleNodes(),
		ProxyUUID:   fixtureUUID,
		ClashFakeIP: fakeIP,
	})
	return string(body)
}

// 开关只换 dns 核心段：A 保持 redir-host，B 是 fake-ip，其余（节点、策略组、规则）逐字相同。
func TestClashMetaFakeIPOnlySwapsDNSCore(t *testing.T) {
	a := clashMetaFakeIPBody(t, false, FormatClash)
	b := clashMetaFakeIPBody(t, true, FormatClash)
	// profile 的 store-fake-ip 两个模板共用（redir-host 下不起作用），其余 fake-ip 字样只在 B。
	if !strings.Contains(a, "enhanced-mode: redir-host") || strings.Contains(strings.ReplaceAll(a, "store-fake-ip: true", ""), "fake-ip") {
		t.Fatal("模板 A 应是 redir-host 且不含 fake-ip")
	}
	for _, want := range []string{
		"enhanced-mode: fake-ip",
		"fake-ip-range: 198.18.0.1/16",
		"fake-ip-filter:",
		`"+.stun.*.*", "+.stun.*.*.*", "*.mcdn.bilivideo.cn"`,
		`"+.meituan.com", "+.meituan.net", "+.dianping.com", "+.sankuai.com"`,
		`"+.qq.com", "+.wechat.com", "+.weixin.com", "+.gtimg.com", "+.qpic.cn", "+.tencent.com", "+.qcloud.com", "+.myqcloud.com", `,
		`"+.tplogin.cn"`, `"+.stun.playstation.net"`, `"+.cmbchina.com"`, `"+.95516.com"`, `"localhost.ptlogin2.qq.com"`,
		`direct-nameserver: ["https://223.5.5.5/dns-query#DIRECT", "https://doh.pub/dns-query#DIRECT"]`,
		`"+.sankuai.com": ["https://223.5.5.5/dns-query#DIRECT"`,
		`nameserver: ["https://1.1.1.1/dns-query#节点选择", "https://8.8.8.8/dns-query#节点选择"]`,
		"nameserver-policy:",
		`"+.cn": ["https://223.5.5.5/dns-query#DIRECT"`,
		`"+.qq.com":`,
		"proxy-server-nameserver:",
		"\nipv6: true\n",
		"\n  ipv6: true\n",
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("模板 B 缺 %q", want)
		}
	}
	// 去掉 dns 段后两份应相同
	cut := func(s string) string {
		i := strings.Index(s, "\ndns:")
		j := strings.Index(s, "\nproxies:")
		return s[:i] + s[j:]
	}
	if cut(a) != cut(b) {
		t.Fatal("A、B 除 dns 段外应逐字相同")
	}
}

// 开关只管 Clash Meta：其他格式输出不变。
func TestClashFakeIPIgnoredByOtherFormats(t *testing.T) {
	for _, f := range []Format{FormatClashPremium, FormatSingbox, FormatStash, FormatURI} {
		if clashMetaFakeIPBody(t, false, f) != clashMetaFakeIPBody(t, true, f) {
			t.Fatalf("格式 %v 不应受 fake-ip 开关影响", f)
		}
	}
}

// 国内直连域名策略取自规则尾段，不含内网后缀。
func TestClashMetaDirectSuffixes(t *testing.T) {
	got := clashMetaDirectSuffixes()
	if len(got) < 50 {
		t.Fatalf("直连域名太少: %d", len(got))
	}
	for _, d := range got {
		if d == "lan" || d == "local" {
			t.Fatalf("不该含内网后缀 %s", d)
		}
	}
}
