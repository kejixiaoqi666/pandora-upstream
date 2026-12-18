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
	if !strings.Contains(a, "enhanced-mode: redir-host") || strings.Contains(a, "fake-ip") {
		t.Fatal("模板 A 应是 redir-host 且不含 fake-ip")
	}
	for _, want := range []string{
		"enhanced-mode: fake-ip",
		"fake-ip-range: 198.18.0.1/16",
		"fake-ip-filter:",
		`"+.stun.*.*", "+.stun.*.*.*", "*.mcdn.bilivideo.cn"`,
		`"+.meituan.com", "+.meituan.net", "+.dianping.com", "+.sankuai.com"`,
		`"+.qq.com", "+.wechat.com", "+.weixin.com", "+.gtimg.com", "+.qpic.cn", "+.tencent.com", "+.qcloud.com", "+.myqcloud.com"]`,
		`default-nameserver:`,
		`nameserver: ["https://223.5.5.5/dns-query#DIRECT", "https://1.12.12.12/dns-query#DIRECT"]`,
		`fallback: ["https://1.1.1.1/dns-query#节点选择", "https://8.8.8.8/dns-query#节点选择"]`,
		`fallback-lazy-query: true`,
		"fallback-filter:\n    geoip: true\n    geoip-code: CN\n    ipcidr: [240.0.0.0/4, 0.0.0.0/32, 127.0.0.1/32]",
		"nameserver-policy:",
		`"+.sankuai.com": ["https://223.5.5.5/dns-query#DIRECT", "https://1.12.12.12/dns-query#DIRECT"]`,
		`"+.cn": ["https://223.5.5.5/dns-query#DIRECT", "https://1.12.12.12/dns-query#DIRECT"]`,
		`"+.qq.com":`,
		"proxy-server-nameserver:",
		"\nipv6: true\n",
		"\n  ipv6: true\n",
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("模板 B 缺 %q", want)
		}
	}
	if strings.Contains(b, "direct-nameserver:") {
		t.Fatal("模板 B 不应再写冗余 direct-nameserver（避免独立缓存重复解析）")
	}
	if strings.Contains(strings.ToUpper(b), "GEOSITE") {
		t.Fatal("模板 B 不应包含 GEOSITE")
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

// 模板 B 改动不得影响节点伪装域名与自有私有 DoH 解析链路（default-nameserver、proxy-server-nameserver、proxy-server-nameserver-policy）。
func TestClashMetaFakeIPPreservesPrivateDoHAndCoverPolicy(t *testing.T) {
	covers := map[string]string{"203.0.113.10": "cdn.example.org"}
	backup := "https://backup.example.net/pfx/tok0123456789abcdef/dns-query"
	renderWith := func(fakeIP bool) string {
		body, _, _ := RenderRequest(Request{
			Format:      FormatClash,
			Nodes:       coverFixtureNodes(),
			ProxyUUID:   fixtureUUID,
			Covers:      covers,
			DoHURL:      testDoH,
			DoHBackups:  []string{backup},
			DNSBackups:  []string{"udp://192.0.2.7:4003", "tcp://192.0.2.7:4003"},
			ClashFakeIP: fakeIP,
		})
		return string(body)
	}
	a := renderWith(false)
	b := renderWith(true)

	extractLine := func(s, prefix string) string {
		for _, line := range strings.Split(s, "\n") {
			if strings.HasPrefix(line, prefix) {
				return line
			}
		}
		t.Fatalf("未找到前缀 %q", prefix)
		return ""
	}
	for _, prefix := range []string{"  default-nameserver:", "  proxy-server-nameserver:"} {
		if la, lb := extractLine(a, prefix), extractLine(b, prefix); la != lb {
			t.Fatalf("%s 在 A/B 间不一致:\nA=%s\nB=%s", prefix, la, lb)
		}
	}
	extractPolicy := func(s string) string {
		i := strings.Index(s, "  proxy-server-nameserver-policy:\n")
		j := strings.Index(s, "\nproxies:")
		if i < 0 || j <= i {
			t.Fatalf("缺少 proxy-server-nameserver-policy 段")
		}
		return s[i:j]
	}
	if pa, pb := extractPolicy(a), extractPolicy(b); pa != pb {
		t.Fatalf("proxy-server-nameserver-policy 在 A/B 间不一致:\nA=%s\nB=%s", pa, pb)
	}
}

// 空节点下开启模板 B 时，仍必须保留「节点选择」策略组定义，避免 fallback 中的 #节点选择 引用悬空。
func TestClashMetaFakeIPEmptyNodesStillValidGroupRef(t *testing.T) {
	body, _, count := RenderRequest(Request{
		Format:      FormatClash,
		Nodes:       nil,
		ProxyUUID:   fixtureUUID,
		ClashFakeIP: true,
	})
	s := string(body)
	if count != 0 {
		t.Fatalf("空节点计数应为 0，实际 %d", count)
	}
	if !strings.Contains(s, "  - {name: 节点选择, type: select, proxies: [DIRECT]}") {
		t.Fatalf("空节点缺少节点选择策略组定义:\n%s", s)
	}
	if !strings.Contains(s, `fallback: ["https://1.1.1.1/dns-query#节点选择", "https://8.8.8.8/dns-query#节点选择"]`) {
		t.Fatalf("空节点缺少 fallback 配置:\n%s", s)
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
