package render

// Clash Meta 的 fake-ip 模板（B）：后台「订阅模板」页的全站开关打开后，Clash Meta 订阅只把 dns 段换成这里的写法，
// 其余与缺省模板 A（redir-host）共用同一份（clash_meta.go 的 clashMetaDNSCore 是 A 的这一段）。
//
// 架构（免 GEOSITE 全客户端兼容版）：
//   - 保持 enhanced-mode: fake-ip；
//   - nameserver 使用国内纯 IP DoH（阿里 223.5.5.5 与腾讯 1.12.12.12，均带 #DIRECT 且具备官方 IP SAN），
//     免去 DoH 域名引导解析并免疫 53 端口劫持，确保不在固定列表内的国内 App/CDN 也能拿到本省运营商 IP 并命中 GEOIP,CN；
//   - fallback 使用境外纯 IP DoH（1.1.1.1 / 8.8.8.8 #节点选择），配合 fallback-lazy-query: true 与 fallback-filter
//     （geoip-code: CN + 常见污染保留段）：当国内 DoH 返回中国 IP 时直接命中返回、不发境外 fallback 请求，
//     仅当返回非中国 IP 或污染保留地址时才经代理走境外 DoH 复核；
//   - nameserver-policy 保留对 clashMetaDirectSuffixes()（rules 尾段的直连后缀，含 Apple/Microsoft/常用国内 App）
//     显式走国内纯 IP DoH，即使苹果/微软等解析出非 CN 任播 IP 也不触发 fallback；
//   - 不额外写 direct-nameserver，让 DIRECT 出站复用主解析器缓存，避免 GEOIP,CN 命中后直连拨号再查一次空缓存；
//   - default-nameserver、proxy-server-nameserver 与 proxy-server-nameserver-policy（节点伪装域名私有 DoH）均原样保留。
//
// 依据 mihomo 文档（wiki.metacubex.one）：
//   - nameserver / fallback 里 `#组名` 指定该 DoH 的出口策略组，DoH 写成 IP 免去先解析 DoH 域名；
//   - nameserver-policy 的键是域名通配（`+.` 开头匹配自身与全部子域），按配置顺序匹配，且匹配到 policy 时跳过 fallback；
//   - fake-ip-filter 里的域名返回真实 IP（局域网、时间同步、系统连通性检查及长连接直连域名）；
//   - 节点域名仍只走 proxy-server-nameserver 与 proxy-server-nameserver-policy，不受 fake-ip 影响。

import (
	"strings"
)

// 模板 B 的国内纯 IP DoH（阿里与腾讯，均带官方 IP SAN，免二次解析 DoH 域名、免疫 53 端口劫持）。
const clashMetaFakeIPCNDoH = `["https://223.5.5.5/dns-query#DIRECT", "https://1.12.12.12/dns-query#DIRECT"]`

// 境外 DoH：用 IP 写地址，经节点选择出去。
const clashMetaForeignDoH = `["https://1.1.1.1/dns-query#节点选择", "https://8.8.8.8/dns-query#节点选择"]`

// fallback-filter 拦截的污染/保留地址（配合 geoip-code: CN，非中国 IP 或下列地址才回退境外 DoH）。
const clashMetaFallbackFilterIPCIDR = `[240.0.0.0/4, 0.0.0.0/32, 127.0.0.1/32]`

// fake-ip 不接管的域名：局域网、时间同步、各系统的联网检测（返回假地址会让系统判成没网）、STUN（P2P 打洞要真地址），
// 以及拿到假地址容易出错的国内长连接 App：B 站 MCDN、美团系、腾讯系（微信、QQ）。
const clashMetaFakeIPFilter = `["*.lan", "*.local", "time.*.com", "time.*.gov", "time.*.edu.cn", "ntp.*.com", "+.pool.ntp.org", ` +
	`"+.msftconnecttest.com", "+.msftncsi.com", "captive.apple.com", "connectivitycheck.gstatic.com", "connectivitycheck.android.com", ` +
	`"+.stun.*.*", "+.stun.*.*.*", "*.mcdn.bilivideo.cn", ` +
	`"+.meituan.com", "+.meituan.net", "+.dianping.com", "+.sankuai.com", ` +
	`"+.qq.com", "+.wechat.com", "+.weixin.com", "+.gtimg.com", "+.qpic.cn", "+.tencent.com", "+.qcloud.com", "+.myqcloud.com"]`

// clashMetaFakeIPDNSCore 在 init 里拼好：国内纯 IP DoH 为主、非 CN IP 回退境外 DoH，直连域名后缀走策略跳过回退。
var clashMetaFakeIPDNSCore = buildFakeIPDNSCore()

func buildFakeIPDNSCore() string {
	var b strings.Builder
	b.WriteString("  enhanced-mode: fake-ip\n")
	b.WriteString("  fake-ip-range: 198.18.0.1/16\n")
	b.WriteString("  fake-ip-filter: " + clashMetaFakeIPFilter + "\n")
	b.WriteString("  use-hosts: true\n")
	b.WriteString("  use-system-hosts: false\n")
	b.WriteString("  cache-algorithm: arc\n")
	b.WriteString("  default-nameserver: " + clashMetaDefaultNameserver + "\n")
	b.WriteString("  nameserver: " + clashMetaFakeIPCNDoH + "\n")
	b.WriteString("  fallback: " + clashMetaForeignDoH + "\n")
	b.WriteString("  fallback-lazy-query: true\n")
	b.WriteString("  fallback-filter:\n")
	b.WriteString("    geoip: true\n")
	b.WriteString("    geoip-code: CN\n")
	b.WriteString("    ipcidr: " + clashMetaFallbackFilterIPCIDR + "\n")
	b.WriteString("  nameserver-policy:\n")
	for _, d := range clashMetaDirectSuffixes() {
		b.WriteString("    \"+." + d + "\": " + clashMetaFakeIPCNDoH + "\n")
	}
	b.WriteString("  proxy-server-nameserver: " + clashMetaDoH)
	return b.String()
}

// clashMetaDirectSuffixes 取规则里写成 DOMAIN-SUFFIX,x,DIRECT 的域名，保持规则里的顺序；
// 内网后缀（lan、local）已在 fake-ip-filter，不进策略。
func clashMetaDirectSuffixes() []string {
	var out []string
	for _, line := range strings.Split(clashMetaRulesTail, "\n") {
		parts := strings.Split(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")), ",")
		if len(parts) == 3 && parts[0] == "DOMAIN-SUFFIX" && parts[2] == "DIRECT" {
			out = append(out, parts[1])
		}
	}
	return out
}
