package render

import (
	"regexp"
	"strings"
	"testing"
)

// 旧系统的模板（Xboard 库里存的那份）沿用到内置 Meta 模板：策略组与 DNS。
// 2026-11-09 用户定：保留节点选择、自动选择、故障转移，这一版去掉 AI 服务。
// 下面几条都是对着旧模板的行为写的；改模板要连这里一起改。

func clashMetaBody(t *testing.T) string {
	t.Helper()
	body, _, _ := RenderRequest(Request{
		Format:    FormatClash,
		Nodes:     sampleNodes(),
		ProxyUUID: fixtureUUID,
		InfoLines: []string{"剩余流量：1.00 GB"},
		// 两组预置分流组开着（与升级上来的站点一致）
		RuleGroups: PresetRuleGroups(),
	})
	return string(body)
}

func groupLine(t *testing.T, body, name string) string {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "  - {name: "+name+",") {
			return line
		}
	}
	t.Fatalf("没有策略组 %q:\n%s", name, body)
	return ""
}

func TestClashMetaGroupsFollowLegacyTemplate(t *testing.T) {
	body := clashMetaBody(t)

	main := groupLine(t, body, "节点选择")
	for _, want := range []string{"自动选择", "故障转移", "DIRECT", `"剩余流量：1.00 GB"`} {
		if !strings.Contains(main, want) {
			t.Fatalf("节点选择缺 %s: %s", want, main)
		}
	}

	failover := groupLine(t, body, "故障转移")
	if !strings.Contains(failover, "type: fallback") || !strings.Contains(failover, "expected-status: 204") || strings.Contains(failover, "剩余流量") {
		t.Fatalf("故障转移应是 fallback、只认 204 且不含信息节点: %s", failover)
	}
	if auto := groupLine(t, body, "自动选择"); strings.Contains(auto, "剩余流量") || !strings.Contains(auto, "lazy: true") || !strings.Contains(auto, "expected-status: 204") {
		t.Fatalf("自动选择不含信息节点、lazy 且只认 204: %s", auto)
	}
	if !strings.Contains(groupLine(t, body, "流媒体"), "[节点选择,") {
		t.Fatal("流媒体应跟节点选择")
	}
}

// 这一版没有 AI 服务与 AI自动：组、规则目标、DNS 策略里都不能再引用它们，否则 mihomo 会因找不到策略组整份加载失败。
func TestClashMetaHasNoAIGroup(t *testing.T) {
	if body := clashMetaBody(t); strings.Contains(body, "AI 服务") || strings.Contains(body, "AI自动") {
		t.Fatalf("不该再有 AI 服务 / AI自动:\n%s", body)
	}
	empty, _, _ := RenderRequest(Request{Format: FormatClash, ProxyUUID: fixtureUUID})
	if strings.Contains(string(empty), "AI 服务") || strings.Contains(string(empty), "AI自动") {
		t.Fatal("没有节点时也不该引用 AI 服务")
	}
}

func TestClashMetaDNSFollowLegacyTemplate(t *testing.T) {
	body := clashMetaBody(t)
	for _, want := range []string{
		"cache-algorithm: arc",
		"enhanced-mode: redir-host",
		`proxy-server-nameserver: ["https://223.5.5.5/dns-query#DIRECT", "https://doh.pub/dns-query#DIRECT"]`,
		"default-nameserver:",
		// 显式写 nameserver：不写时部分安卓客户端自己塞明文的境外 DNS，国内 App 解析出错或超时
		`
  nameserver: ["https://223.5.5.5/dns-query#DIRECT", "https://doh.pub/dns-query#DIRECT"]
`,
		// 美团系 App 被嗅探改写目标后连不上
		`skip-domain: ['Mijia Cloud', dlg.io.mi.com, '+.meituan.com', '+.meituan.net', '+.dianping.com', '+.sankuai.com']`,
		"DOMAIN-SUFFIX,dpfile.com,DIRECT\n",
		"DOMAIN-SUFFIX,maoyan.com,DIRECT\n",
		"DOMAIN-SUFFIX,sankuai.com,DIRECT\n",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("模板 A 缺 %q", want)
		}
	}
	// 模板 A 不写 nameserver-policy（只有模板 B fake-ip 用）
	if strings.Contains(body, "nameserver-policy:") && !strings.Contains(body, "proxy-server-nameserver-policy:") {
		t.Fatal("不该再有 nameserver-policy")
	}
}

// Copilot 域名必须排在 microsoft.com 直连之前，否则 copilot.microsoft.com 会被直连规则先吃掉。
func TestClashMetaCopilotBeforeMicrosoftDirect(t *testing.T) {
	body := clashMetaBody(t)
	gh := strings.Index(body, "DOMAIN-SUFFIX,githubcopilot.com,节点选择")
	copilot := strings.Index(body, "DOMAIN-SUFFIX,copilot.microsoft.com,节点选择")
	ms := strings.Index(body, "DOMAIN-SUFFIX,microsoft.com,DIRECT")
	if gh < 0 || copilot < 0 || ms < 0 || copilot > ms {
		t.Fatalf("Copilot 规则缺失或排在 microsoft.com 直连之后: %d %d %d", gh, copilot, ms)
	}
}

// IPv6 总开关与 dns 的 ipv6 都要开：mihomo 的 ipv6 关掉后，连 IPv6 域名、IPv6 字面量与每节点 ip-version 都不会走 IPv6，
// 只走 IPv6 的入口（2026-11-09 高速UDP 的中转域名只有 AAAA）会全部连不上。
func TestClashMetaEnablesIPv6(t *testing.T) {
	body := clashMetaBody(t)
	if !strings.Contains(body, "\nipv6: true\n") {
		t.Fatalf("顶部缺 ipv6: true:\n%s", body)
	}
	if !strings.Contains(body, "\n  ipv6: true\n") {
		t.Fatalf("dns 段缺 ipv6: true:\n%s", body)
	}
	if strings.Contains(body, "ipv6: false") {
		t.Fatalf("不该再有 ipv6: false:\n%s", body)
	}
}

// clashFirstDomainRule 按 Clash 的规则顺序找域名第一条命中的域名规则，返回它的策略。
// 走到 GEOIP 或 MATCH 还没命中时返回空串：靠解析出的 IP 判定，不算域名规则管住了。
// AND（只用来配 PROCESS-NAME）与 IP 规则不看域名，跳过。
func clashFirstDomainRule(t *testing.T, body, domain string) string {
	t.Helper()
	_, rules, ok := strings.Cut(body, "\nrules:\n")
	if !ok {
		t.Fatal("没有 rules 段")
	}
	for _, line := range strings.Split(rules, "\n") {
		line = strings.TrimPrefix(strings.TrimSpace(line), "- ")
		kind, rest, _ := strings.Cut(line, ",")
		value, target, _ := strings.Cut(rest, ",")
		hit := false
		switch kind {
		case "DOMAIN":
			hit = domain == value
		case "DOMAIN-SUFFIX":
			hit = domain == value || strings.HasSuffix(domain, "."+value)
		case "DOMAIN-KEYWORD":
			hit = strings.Contains(domain, value)
		case "DOMAIN-REGEX":
			hit = regexp.MustCompile(value).MatchString(domain)
		case "GEOIP", "MATCH":
			return ""
		case "AND", "IP-CIDR", "IP-CIDR6", "IP-ASN", "":
		default:
			t.Fatalf("未覆盖的规则类型 %s", kind)
		}
		if hit {
			return target
		}
	}
	return ""
}

// 国内 App 的域名要由域名规则直连：只靠 GEOIP,CN 时，境外 CDN 或经代理解析出的地址会让它们绕道节点，
// 短剧、小说、游戏等 App 变慢或被风控。也不能被排在前面的 AI、流媒体、分流组规则（如 Antigravity 的 DOMAIN-REGEX）先抢走。
func TestClashMetaDomesticAppsDirectByDomain(t *testing.T) {
	body := clashMetaBody(t)
	for _, d := range []string{
		"163yun.com", "aki-game.com", "bhsr.com", "byteimg.com", "changdunovel.com", "ecombdapi.com",
		"fqnovel.com", "fqnovelpic.com", "fqnovelvod.com", "heytapmobi.com", "honor.com", "hunantv.com",
		"kurogames.com", "mgtv.com", "mihoyo.com", "miyoushe.com", "tiebapic.com", "udache.com",
		"vivo.com", "wegame.com", "xiaojukeji.com", "yuanshen.com", "zijieapi.com",
	} {
		for _, host := range []string{d, "api." + d} {
			if got := clashFirstDomainRule(t, body, host); got != "DIRECT" {
				t.Errorf("%s 第一条命中的域名规则应为 DIRECT，实际 %q", host, got)
			}
		}
	}
}
