package render

// Clash Meta 的 fake-ip 模板（B）：后台「订阅模板」页的全站开关打开后，Clash Meta 订阅只把 dns 段换成这里的写法，
// 其余与缺省模板 A（redir-host）共用同一份（clash_meta.go 的 clashMetaDNSCore 是 A 的这一段）。
//
// 为什么要有 B：A 里普通域名走系统 DNS，国内网络环境的运营商 DNS 会看到所有域名（含 AI 站点）。
// fake-ip 下客户端不先解析域名，要走代理的域名由节点那头解析，本地 DNS 看不到；要直连的域名用国内 DoH 解析。
// 代价：部分手机 App 在 fake-ip 下联网异常（2026-11-10 弃用过），所以 B 只是可选项，缺省仍是 A。
//
// 依据 mihomo 文档（wiki.metacubex.one）：
//   - nameserver 里 `#组名` 指定该 DoH 的出口策略组，DoH 写成 IP 免去先解析 DoH 域名；
//   - nameserver-policy 的键是域名通配（`+.` 开头匹配自身与全部子域），按配置顺序匹配；
//   - fake-ip-filter 里的域名返回真实 IP（局域网、时间同步、系统连通性检查）；
//   - 节点域名仍只走 proxy-server-nameserver 与 proxy-server-nameserver-policy，不受 fake-ip 影响。

import (
	"strings"
)

// 境外 DoH：用 IP 写地址，经节点选择出去（不用国内 DNS 解析境外域名，也不让本地运营商看到）。
const clashMetaForeignDoH = `["https://1.1.1.1/dns-query#节点选择", "https://8.8.8.8/dns-query#节点选择"]`

// fake-ip 不接管的域名：局域网、时间同步、各系统的联网检测（返回假地址会让系统判成没网）、STUN（P2P 打洞要真地址），
// 以及拿到假地址容易出错的国内长连接 App：B 站 MCDN、美团系、腾讯系（微信、QQ）。
// 12-07 补：路由器管理页、游戏机联机与探测、对时、STUN、国内音乐版权、PCDN、网银控件、本地登录（参考配置的豁免表）。
const clashMetaFakeIPFilter = `["*.lan", "*.local", "time.*.com", "time.*.gov", "time.*.edu.cn", "ntp.*.com", "+.pool.ntp.org", ` +
	`"+.msftconnecttest.com", "+.msftncsi.com", "captive.apple.com", "connectivitycheck.gstatic.com", ` +
	`"connectivitycheck.android.com", "+.stun.*.*", "+.stun.*.*.*", "*.mcdn.bilivideo.cn", "+.meituan.com", ` +
	`"+.meituan.net", "+.dianping.com", "+.sankuai.com", "+.qq.com", "+.wechat.com", "+.weixin.com", ` +
	`"+.gtimg.com", "+.qpic.cn", "+.tencent.com", "+.qcloud.com", "+.myqcloud.com", "+.lan", "+.local", ` +
	`"+.localdomain", "+.internal", "+.example", "+.invalid", "+.localhost", "+.test", "+.home.arpa", ` +
	`"+.plex.direct", "router.asus.com", "+.hiwifi.com", "+.miwifi.com", "+.mywifi.com", "+.tplogin.cn", ` +
	`"+.falogin.cn", "+.peiluyou.com", "+.tendawifi.com", "+.mercurywifi.com.cn", "+.phicomm.me", ` +
	`"+.ess.apple.com", "+.push.apple.com", "connect.rom.miui.com", "connectivitycheck.platform.hicloud.com", ` +
	`"+.srv.nintendo.net", "+.stun.playstation.net", "xbox.*.microsoft.com", "+.xboxlive.com", ` +
	`"+.battlenet.com.cn", "+.wotgame.cn", "+.wggames.cn", "+.wowsgame.cn", "+.wargaming.net", "time.*.apple.com", ` +
	`"time-ios.apple.com", "time1.*.com", "time2.*.com", "time3.*.com", "time4.*.com", "time5.*.com", ` +
	`"time6.*.com", "time7.*.com", "ntp1.*.com", "ntp2.*.com", "ntp3.*.com", "ntp4.*.com", "ntp5.*.com", ` +
	`"ntp6.*.com", "ntp7.*.com", "*.time.edu.cn", "*.ntp.org.cn", "time1.cloud.tencent.com", "ntp.aliyun.com", ` +
	`"stun.*.*", "stun.*.*.*", "+.stun.*.*.*.*", "lens.l.google.com", "localhost.ptlogin2.qq.com", ` +
	`"localhost.sec.qq.com", "localhost.work.weixin.qq.com", "+.music.163.com", "+.126.net", "musicapi.taihe.com", ` +
	`"music.taihe.com", "songsearch.kugou.com", "trackercdn.kugou.com", "+.xycdn.com", "+.onethingpcs.com", ` +
	`"+.mcdn.bilivideo.cn", "+.pcdn.bilivideo.cn", "+.szbdyd.com", "+.media.dssott.com", "+.cmbchina.com", ` +
	`"+.cmbimg.com", "+.95516.com"]`

// clashMetaFakeIPDNSCore 在 init 里拼好：国内直连域名（与规则里的 DIRECT 域名后缀同一份）走国内 DoH，其余走境外 DoH。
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
	b.WriteString("  nameserver: " + clashMetaForeignDoH + "\n")
	b.WriteString("  nameserver-policy:\n")
	for _, d := range clashMetaDirectSuffixes() {
		b.WriteString("    \"+." + d + "\": " + clashMetaDoH + "\n")
	}
	b.WriteString("  proxy-server-nameserver: " + clashMetaDoH + "\n")
	// 直连出口的真实解析走国内 DoH：不在 nameserver-policy 里的国内站点直连时也拿到国内 CDN 地址（12-07）。
	b.WriteString("  direct-nameserver: " + clashMetaDoH)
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
