package render

// 苹果推送（APNs）直连：iPhone 在后台收通知，靠系统与苹果推送服务器之间常开的一条长连接。推送服务器在 17.0.0.0/8
// （登记在美国，GEOIP,CN 不命中），没有这几条规则时整条连接走节点：节点重启、换节点或连接空闲被回收后，系统要过很久
// 才发现连接断了，这期间 Telegram 等 App 的通知都到不了，点开 App 才弹出来（xiaobai 12-30 收到的反馈）。国内直连苹果推送是通的。
//
// 系统常直接拿 IP 连推送服务器（端口 5223，嗅探只看 443 等端口），规则看不到域名，所以除 push.apple.com 外还按 IP 段匹配；
// 只列推送服务器所在的几段，不放整个 17.0.0.0/8。带 no-resolve，不为匹配这几条多查一次 DNS。
// 社区规则里常见的 akadns.net、apple.com.edgekey.net 是 CNAME 目标，客户端按请求的域名匹配，写了也匹配不到，不加。

import "strings"

const applePushDomain = "push.apple.com"

var applePushCIDRs = []string{
	"17.57.144.0/22",
	"17.188.20.0/23",
	"17.188.128.0/18",
	"17.249.0.0/16",
	"17.252.0.0/16",
	"2403:300:a42::/48",
	"2403:300:a51::/48",
	"2620:149:a44::/48",
	"2a01:b740:a42::/48",
}

// applePushTextRules 是文本格式（Clash 系、Surge、Surfboard）的推送直连规则：域名一行（withDomain 时）加各 IP 段，
// 每行以 prefix 开头、以换行结尾。Clash Meta 已有 apple.com 直连，不再写域名。
func applePushTextRules(prefix string, withDomain bool) string {
	var b strings.Builder
	if withDomain {
		b.WriteString(prefix + "DOMAIN-SUFFIX," + applePushDomain + ",DIRECT\n")
	}
	for _, c := range applePushCIDRs {
		kind := "IP-CIDR"
		if strings.Contains(c, ":") {
			kind = "IP-CIDR6"
		}
		b.WriteString(prefix + kind + "," + c + ",DIRECT,no-resolve\n")
	}
	return b.String()
}

// singboxApplePushRule 是 sing-box 的推送直连路由规则（同一条规则里域名与 IP 字段是「或」）。
func singboxApplePushRule() map[string]any {
	return map[string]any{
		"domain_suffix": []string{applePushDomain},
		"ip_cidr":       applePushCIDRs,
		"action":        "route", "outbound": "direct",
	}
}
