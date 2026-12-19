package render

// Clash Meta（mihomo）内置模板：通用选项、dns、分组与分流规则一并给出，不再只有一条 GEOIP,CN。
// Clash Premium 与 Stash 不认其中的一部分写法（mihomo 专有字段、proxy-server-nameserver 的 DoH 等），仍用 defaultClashTemplate。
//
// 依据 mihomo 文档（wiki.metacubex.one）：
//   - dns 里设了 proxy-server-nameserver 时，节点域名只按它与 proxy-server-nameserver-policy 解析，nameserver-policy 对节点域名不生效；
//   - default-nameserver 只能写 IP，用来解析 DoH 服务器自己的域名；
//   - unified-delay 去掉握手差异，延迟数字在不同协议之间可比；
//   - 不用外部规则集，也不写 GEOSITE：移动端（如关了远程 Geo 下载的 iOS Nextin）没有离线分类包时内核起不来。

import (
	"slices"
	"strconv"
	"strings"
)

const (
	phDNSPolicy = "{{dns_policy}}"
	phDNSCore   = "{{dns_core}}"
	phRules     = "{{rules}}"
)

// clashMetaDNSCore 是模板 A（redir-host，缺省）dns 段里 ipv6 之后到 proxy-server-nameserver 的部分；
// 模板 B（fake-ip）换成 clashMetaFakeIPDNSCore，其余（通用选项、sniffer、节点、策略组、规则）与 A 共用同一份。
const clashMetaDNSCore = `  enhanced-mode: redir-host
  use-hosts: true
  use-system-hosts: false
  cache-algorithm: arc
  default-nameserver: ` + clashMetaDefaultNameserver + `
  nameserver: ` + clashMetaDoH + `
  proxy-server-nameserver: ` + clashMetaDoH

// indentClashMetaDNS 把后台填的自定义 dns 段放到 dns: 下：每个非空行缩进两格，末尾不留换行
// （模板里 {{dns_core}} 后面紧跟换行与 {{dns_policy}}）。只有顶层是块式映射时这样拼才对，settings 保存时已规范成这种写法。
func indentClashMetaDNS(custom string) string {
	lines := strings.Split(strings.TrimRight(custom, "\n"), "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = "  " + l
		}
	}
	return strings.Join(lines, "\n")
}

// 国内 DoH：用 IP 写地址，免去先解析 DoH 域名；节点域名也用它们解析（不用 system，避免被本地网络污染）。
// #DIRECT 显式固定直连出口，避免用户调整策略或网络环境后，公共 DoH 的查询绕经代理。
const clashMetaDoH = `["https://223.5.5.5/dns-query#DIRECT", "https://doh.pub/dns-query#DIRECT"]`

const defaultClashMetaTemplate = `mixed-port: 7890
allow-lan: false
mode: rule
log-level: info
ipv6: true
unified-delay: true
tcp-concurrent: true
profile:
  store-selected: true

sniffer:
  enable: true
  force-dns-mapping: true
  parse-pure-ip: false
  override-destination: true
  sniff:
    TLS: {ports: [443, 8443], override-destination: true}
    HTTP: {ports: [80, 8080-8880], override-destination: true}
    QUIC: {ports: [443]}
  skip-domain: ['Mijia Cloud', dlg.io.mi.com, '+.meituan.com', '+.meituan.net', '+.dianping.com', '+.sankuai.com']

dns:
  enable: true
  ipv6: true
{{dns_core}}
{{dns_policy}}
{{proxies}}

proxy-groups:
{{proxy_groups}}

rules:
{{rules}}
`

// clashMetaRules 是内置分流规则，从上到下匹配：内网与几条广告域名，AI 与流媒体（上游规则，由 tools/clashrulesgen 生成，
// 在 clash_meta_rules_data.go），苹果、微软、国内常用站点直连，最后 GEOIP,CN 直连、其余走节点选择。
// 自己写的通用部分只用域名后缀。groupRules 是开着的分流组的规则（ruleGroupSet.textRules），排在通用 AI 规则之前；
// 没有开着的分流组时为空串。trailingRules 是排在 GEOIP,CN 之后、MATCH 之前的兜底（ruleGroupSet.clashMetaTrailingRules），可为空串。
func clashMetaRules(groupRules, trailingRules string) string {
	// OpenAI 的 events.statsigapi.net 比预置 Claude 组的 statsigapi.net 更具体，提到分流组前面；
	// 反过来 Claude 组的 anthropic.auth0.com 必须先于 OpenAI 的 auth0.com（分流组整体排在通用 AI 规则前）。
	const events = "  - DOMAIN-SUFFIX,events.statsigapi.net,节点选择\n"
	ai := clashMetaAIRules
	head := clashMetaRulesHead + "\n"
	if strings.Contains(ai, events) {
		head += events
		ai = strings.Replace(ai, events, "", 1)
	}
	if groupRules != "" {
		head += groupRules + "\n"
	}
	tail := clashMetaRulesTail
	if trailingRules != "" {
		tail = strings.Replace(tail, "\n"+clashMetaRulesMatch, "\n"+trailingRules+"\n"+clashMetaRulesMatch, 1)
	}
	return head + ai + "\n" + clashMetaStreamRules + "\n" + tail
}

// clashMetaRulesMatch 是内置规则的最后一行。
const clashMetaRulesMatch = "  - MATCH,节点选择"

const clashMetaRulesHead = `  - DOMAIN-SUFFIX,lan,DIRECT
  - DOMAIN-SUFFIX,local,DIRECT
  - IP-CIDR,127.0.0.0/8,DIRECT,no-resolve
  - IP-CIDR,10.0.0.0/8,DIRECT,no-resolve
  - IP-CIDR,172.16.0.0/12,DIRECT,no-resolve
  - IP-CIDR,192.168.0.0/16,DIRECT,no-resolve
  - IP-CIDR,100.64.0.0/10,DIRECT,no-resolve
  - IP-CIDR,224.0.0.0/4,DIRECT,no-resolve
  - IP-CIDR6,fe80::/10,DIRECT,no-resolve
  - DOMAIN-SUFFIX,doubleclick.net,REJECT
  - DOMAIN-SUFFIX,googlesyndication.com,REJECT
  - DOMAIN-SUFFIX,googleadservices.com,REJECT
  - DOMAIN-SUFFIX,mmstat.com,REJECT
  - DOMAIN-SUFFIX,umeng.com,REJECT
  - DOMAIN-SUFFIX,umengcloud.com,REJECT
  - DOMAIN-SUFFIX,vungle.com,REJECT
  - DOMAIN-SUFFIX,mopub.com,REJECT
  - DOMAIN-SUFFIX,githubcopilot.com,节点选择
  - DOMAIN-SUFFIX,copilot.microsoft.com,节点选择
  - DOMAIN,copilot-proxy.githubusercontent.com,节点选择`

const clashMetaRulesTail = `  - DOMAIN-SUFFIX,apple.com,DIRECT
  - DOMAIN-SUFFIX,icloud.com,DIRECT
  - DOMAIN-SUFFIX,icloud-content.com,DIRECT
  - DOMAIN-SUFFIX,me.com,DIRECT
  - DOMAIN-SUFFIX,mzstatic.com,DIRECT
  - DOMAIN-SUFFIX,aaplimg.com,DIRECT
  - DOMAIN-SUFFIX,cdn-apple.com,DIRECT
  - DOMAIN-SUFFIX,apple-cloudkit.com,DIRECT
  - DOMAIN-SUFFIX,apple-mapkit.com,DIRECT
  - DOMAIN-SUFFIX,microsoft.com,DIRECT
  - DOMAIN-SUFFIX,microsoftonline.com,DIRECT
  - DOMAIN-SUFFIX,office.com,DIRECT
  - DOMAIN-SUFFIX,office365.com,DIRECT
  - DOMAIN-SUFFIX,windowsupdate.com,DIRECT
  - DOMAIN-SUFFIX,msftconnecttest.com,DIRECT
  - DOMAIN-SUFFIX,cn,DIRECT
  - DOMAIN-SUFFIX,126.com,DIRECT
  - DOMAIN-SUFFIX,126.net,DIRECT
  - DOMAIN-SUFFIX,127.net,DIRECT
  - DOMAIN-SUFFIX,163.com,DIRECT
  - DOMAIN-SUFFIX,163yun.com,DIRECT
  - DOMAIN-SUFFIX,360buyimg.com,DIRECT
  - DOMAIN-SUFFIX,36kr.com,DIRECT
  - DOMAIN-SUFFIX,acfun.tv,DIRECT
  - DOMAIN-SUFFIX,aki-game.com,DIRECT
  - DOMAIN-SUFFIX,alicdn.com,DIRECT
  - DOMAIN-SUFFIX,alipay.com,DIRECT
  - DOMAIN-SUFFIX,alipayobjects.com,DIRECT
  - DOMAIN-SUFFIX,aliyun.com,DIRECT
  - DOMAIN-SUFFIX,aliyuncs.com,DIRECT
  - DOMAIN-SUFFIX,amap.com,DIRECT
  - DOMAIN-SUFFIX,autonavi.com,DIRECT
  - DOMAIN-SUFFIX,baidu.com,DIRECT
  - DOMAIN-SUFFIX,baidustatic.com,DIRECT
  - DOMAIN-SUFFIX,bcebos.com,DIRECT
  - DOMAIN-SUFFIX,bdimg.com,DIRECT
  - DOMAIN-SUFFIX,bdstatic.com,DIRECT
  - DOMAIN-SUFFIX,bhsr.com,DIRECT
  - DOMAIN-SUFFIX,bilibili.com,DIRECT
  - DOMAIN-SUFFIX,bilivideo.com,DIRECT
  - DOMAIN-SUFFIX,hdslb.com,DIRECT
  - DOMAIN-SUFFIX,bytedance.com,DIRECT
  - DOMAIN-SUFFIX,bytedns.net,DIRECT
  - DOMAIN-SUFFIX,byteimg.com,DIRECT
  - DOMAIN-SUFFIX,changdunovel.com,DIRECT
  - DOMAIN-SUFFIX,csdn.net,DIRECT
  - DOMAIN-SUFFIX,ctrip.com,DIRECT
  - DOMAIN-SUFFIX,dianping.com,DIRECT
  - DOMAIN-SUFFIX,douban.com,DIRECT
  - DOMAIN-SUFFIX,doubanio.com,DIRECT
  - DOMAIN-SUFFIX,douyin.com,DIRECT
  - DOMAIN-SUFFIX,douyincdn.com,DIRECT
  - DOMAIN-SUFFIX,douyinpic.com,DIRECT
  - DOMAIN-SUFFIX,dpfile.com,DIRECT
  - DOMAIN-SUFFIX,ecombdapi.com,DIRECT
  - DOMAIN-SUFFIX,ele.me,DIRECT
  - DOMAIN-SUFFIX,fqnovel.com,DIRECT
  - DOMAIN-SUFFIX,fqnovelpic.com,DIRECT
  - DOMAIN-SUFFIX,fqnovelvod.com,DIRECT
  - DOMAIN-SUFFIX,gtimg.com,DIRECT
  - DOMAIN-SUFFIX,heytapmobi.com,DIRECT
  - DOMAIN-SUFFIX,honor.com,DIRECT
  - DOMAIN-SUFFIX,huawei.com,DIRECT
  - DOMAIN-SUFFIX,hicloud.com,DIRECT
  - DOMAIN-SUFFIX,hunantv.com,DIRECT
  - DOMAIN-SUFFIX,iqiyi.com,DIRECT
  - DOMAIN-SUFFIX,ixigua.com,DIRECT
  - DOMAIN-SUFFIX,jd.com,DIRECT
  - DOMAIN-SUFFIX,jianshu.com,DIRECT
  - DOMAIN-SUFFIX,kuaishou.com,DIRECT
  - DOMAIN-SUFFIX,kurogames.com,DIRECT
  - DOMAIN-SUFFIX,maoyan.com,DIRECT
  - DOMAIN-SUFFIX,meituan.com,DIRECT
  - DOMAIN-SUFFIX,meituan.net,DIRECT
  - DOMAIN-SUFFIX,mgtv.com,DIRECT
  - DOMAIN-SUFFIX,mi.com,DIRECT
  - DOMAIN-SUFFIX,mihoyo.com,DIRECT
  - DOMAIN-SUFFIX,miui.com,DIRECT
  - DOMAIN-SUFFIX,miyoushe.com,DIRECT
  - DOMAIN-SUFFIX,netease.com,DIRECT
  - DOMAIN-SUFFIX,pinduoduo.com,DIRECT
  - DOMAIN-SUFFIX,pstatp.com,DIRECT
  - DOMAIN-SUFFIX,qcloud.com,DIRECT
  - DOMAIN-SUFFIX,qiniu.com,DIRECT
  - DOMAIN-SUFFIX,qq.com,DIRECT
  - DOMAIN-SUFFIX,qpic.cn,DIRECT
  - DOMAIN-SUFFIX,sankuai.com,DIRECT
  - DOMAIN-SUFFIX,smzdm.com,DIRECT
  - DOMAIN-SUFFIX,snssdk.com,DIRECT
  - DOMAIN-SUFFIX,sogou.com,DIRECT
  - DOMAIN-SUFFIX,sohu.com,DIRECT
  - DOMAIN-SUFFIX,sspai.com,DIRECT
  - DOMAIN-SUFFIX,goofish.com,DIRECT
  - DOMAIN-SUFFIX,taobao.com,DIRECT
  - DOMAIN-SUFFIX,tencent.com,DIRECT
  - DOMAIN-SUFFIX,tenpay.com,DIRECT
  - DOMAIN-SUFFIX,tiebapic.com,DIRECT
  - DOMAIN-SUFFIX,tmall.com,DIRECT
  - DOMAIN-SUFFIX,toutiao.com,DIRECT
  - DOMAIN-SUFFIX,udache.com,DIRECT
  - DOMAIN-SUFFIX,vivo.com,DIRECT
  - DOMAIN-SUFFIX,wechat.com,DIRECT
  - DOMAIN-SUFFIX,wegame.com,DIRECT
  - DOMAIN-SUFFIX,weibo.com,DIRECT
  - DOMAIN-SUFFIX,xiaohongshu.com,DIRECT
  - DOMAIN-SUFFIX,xiaojukeji.com,DIRECT
  - DOMAIN-SUFFIX,xhscdn.com,DIRECT
  - DOMAIN-SUFFIX,ximalaya.com,DIRECT
  - DOMAIN-SUFFIX,xunlei.com,DIRECT
  - DOMAIN-SUFFIX,youku.com,DIRECT
  - DOMAIN-SUFFIX,yuanshen.com,DIRECT
  - DOMAIN-SUFFIX,zhihu.com,DIRECT
  - DOMAIN-SUFFIX,zhimg.com,DIRECT
  - DOMAIN-SUFFIX,zijieapi.com,DIRECT
  - GEOIP,CN,DIRECT
  - MATCH,节点选择`

// clashMetaDNSPolicy 生成 dns 段末尾的 proxy-server-nameserver-policy：每个伪装域名只经这份订阅专属的私有 DoH 解析。
// 私有 DoH 不通时 mihomo 连不上、不回落公网解析，所以不会把握手发给伪装域名背后的真实站点。
// used 是这份订阅里实际写进节点的伪装域名，排序保证输出稳定；没有时返回空串。
// servers 是解析列表（私有 DoH 在前，后面是备用 DoH 与明文 DNS），mihomo 并发问、先答的先用。
func clashMetaDNSPolicy(used map[string]struct{}, servers []string) string {
	if len(used) == 0 {
		return ""
	}
	list := "[" + joinQuoted(servers) + "]"
	names := make([]string, 0, len(used))
	for n := range used {
		names = append(names, n)
	}
	slices.Sort(names)
	var b strings.Builder
	b.WriteString("  proxy-server-nameserver-policy:\n")
	for _, n := range names {
		b.WriteString("    " + strconv.Quote(n) + ": " + list + "\n")
	}
	return b.String()
}

// gstatic 的连通性探测只认 204，拒绝把劫持或错误页当作节点可用。
const probeGstatic = "url: 'https://www.gstatic.com/generate_204', expected-status: 204"

// clashMetaGroups 生成 Meta 的策略组，沿用旧系统模板的行为：
//   - 节点选择：手动，含自动选择、故障转移、信息节点和 DIRECT；
//   - 自动选择（测速取最快）与故障转移（按顺序用第一个可用的），都不含信息节点；
//   - 流媒体：默认跟节点选择，可单独指定节点。
//
// 没有真实节点时节点选择只含 DIRECT，流媒体跟它走。没有 AI 服务组（2026-11-09 用户定，这一版去掉）。
//
// exclusiveNames 是专属协议（hy3、fless、fraw）节点：另有「专属协议」手动组，节点选择与流媒体里照常能手选，
// 但不进自动选择与故障转移，免得测速把还在验证的新协议自动选成出口。只有专属协议节点、没有通用节点时，
// 两个自动组（不能为空）仍放全部节点。
func clashMetaGroups(realNames, infoNames, exclusiveNames []string) string {
	if len(realNames) == 0 {
		return "  - {name: 节点选择, type: select, proxies: [DIRECT]}\n" +
			"  - {name: 流媒体, type: select, proxies: [节点选择]}"
	}
	nodes := joinQuoted(realNames)
	selectNames := nodes
	if len(infoNames) > 0 {
		selectNames = joinQuoted(infoNames) + ", " + nodes
	}
	autoNodes := nodes
	exclusiveRef, exclusiveGroup := "", ""
	if len(exclusiveNames) > 0 {
		if general := slices.DeleteFunc(slices.Clone(realNames), func(n string) bool { return slices.Contains(exclusiveNames, n) }); len(general) > 0 {
			autoNodes = joinQuoted(general)
		}
		exclusiveRef = "专属协议, "
		exclusiveGroup = "\n  - {name: 专属协议, type: select, proxies: [" + joinQuoted(exclusiveNames) + "]}"
	}
	return "  - {name: 节点选择, type: select, proxies: [自动选择, 故障转移, " + exclusiveRef + selectNames + ", DIRECT]}\n" +
		"  - {name: 自动选择, type: url-test, " + probeGstatic + ", interval: 600, tolerance: 300, lazy: true, timeout: 5000, proxies: [" + autoNodes + "]}\n" +
		"  - {name: 故障转移, type: fallback, " + probeGstatic + ", interval: 300, lazy: true, timeout: 5000, proxies: [" + autoNodes + "]}\n" +
		"  - {name: 流媒体, type: select, proxies: [节点选择, " + nodes + "]}" + exclusiveGroup
}
