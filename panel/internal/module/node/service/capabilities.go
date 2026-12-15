package service

import "slices"

// 机器的可选能力清单（批 5.3）：后台服务器详情的「机器」列表按这张表逐项说明这台在线机器与面板协商到了什么，
// 没协商到的写清原因与影响，免得「端口跳跃没下发」「防御没生效」只能翻日志。能力名、中文名与说明只在这里。
// 协商口径不在这里：见 session_queue.go 的 newSession（Hello.features ∩ panelFeatures，访问留证另看建流时的面板开关，分流规则审计看装没装审计端口）。

// CapabilityView 是一台在线机器的一项可选能力。Reason 只在不支持时有：为什么没有、缺了会怎样。
type CapabilityView struct {
	Code      string
	Label     string
	Supported bool
	Reason    string
}

// capabilityDef 是一项能力的说明：missing 是节点端没声明时给管理员看的原因与影响。
type capabilityDef struct {
	code, label, missing string
}

// nodeCapabilities 是要在后台说明的可选能力，按影响从大到小排。新增 panelFeatures 里的能力要同时加在这里（守卫 TestCapabilitiesCoverPanelFeatures）。
var nodeCapabilities = []capabilityDef{
	{FeatureDefenseV1, "防御层", "节点端版本不支持：防御开关与规则包不会下发到这台机器，防御中心对它不生效"},
	{FeatureUpgradeV1, "在线升级", "节点端版本过旧，或机器上没装 root 侧升级助手：后台不能在线升级这台，要用安装命令手动升级"},
	{FeatureRevertV1, "经通道退回上一版", "节点端版本过旧，或不支持在线升级：升级出事时面板不能经通道让这台装回上一版，只能登录节点机手动装回"},
	{FeatureUpgradePreflight, "升级前自检", "节点端没有上报自检能力，升级前请人工核实旧进程和回退副本"},
	{FeatureHy2Hop, "端口跳跃（hysteria2）", "节点端版本不支持：这台服务器的 hysteria2 节点不能设跳跃端口（要求服务器上所有在线机器都支持）"},
	{FeatureProtoHY3, "HY3 协议", "节点端版本不支持：这台服务器不能上线 HY3 节点（要求服务器上所有在线机器都支持）"},
	{FeatureProtoFless, "Fless 协议", "节点端版本不支持：这台服务器不能上线 Fless 节点（要求服务器上所有在线机器都支持）"},
	{FeatureProtoFraw, "Fraw 协议", "节点端版本不支持：这台服务器不能上线 Fraw 节点（要求服务器上所有在线机器都支持）"},
	{FeatureFrawMedia, "Fraw 媒体模式", "节点端版本不支持：这台服务器的 Fraw 节点只能用 DataChannel 模式（要求服务器上所有在线机器都支持）"},
	{FeatureSSUoT, "Shadowsocks UDP over TCP", "节点端版本不支持：这台服务器上 Shadowsocks 节点的「UDP over TCP（客户端）」不进订阅，客户端照常走原生 UDP（要求服务器上所有在线机器都支持）"},
	{FeatureBandwidthLimit, "节点总带宽上限", "节点端版本不支持：这台服务器上节点的「节点总带宽上限」不生效，节点照常下发、不限速（要求服务器上所有在线机器都支持才生效）"},
	{FeatureRuleSets, "国家/地区与域名分类分流", "节点端版本不支持：这台服务器上用了「国家/地区」「域名分类」分流条件的节点不下发（要求服务器上所有在线机器都支持）"},
	{FeatureOutboundGroup, "出站组", "节点端版本不支持：这台服务器上用了出站组的节点不下发（要求服务器上所有在线机器都支持）"},
	{FeatureSendThrough, "出站源 IP", "节点端版本不支持：这台服务器上有出站设了「源 IP」的节点不下发（要求服务器上所有在线机器都支持）"},
	{FeatureListenIP, "监听 IP", "节点端版本不支持：这台服务器上设了「监听 IP」的节点不下发（要求服务器上所有在线机器都支持）"},
	{FeatureConnLimit, "连接数上限", "节点端版本不支持：套餐里的连接数上限在这台机器上不生效（照旧不限）"},
	{FeatureSniff, "按需嗅探（应用层协议）", "节点端版本不支持：这台服务器上用了「应用层协议」分流条件的节点不会下发，域名条件照常、只是不从流量里认域名（要求服务器上所有在线机器都支持）"},
	{FeatureRealitySIDMark, "Reality 专属 short_id", "节点端版本不支持：订阅水印开着时，这台服务器的 Reality 线路照旧下发原 short_id，节点日志认不出是谁的配置（要求服务器上所有在线机器都支持）"},
	{FeatureChainExternal, "链式组外部落地", "节点端版本不支持：以这台服务器上的节点为入口的链式组，外部落地成员不下发、不进订阅（要求服务器上所有在线机器都支持）"},
	{FeatureOutboundProto, "多协议出站（链式外部落地）", "节点端版本不支持：入口节点在这台服务器上的链式组，vless / vmess / trojan 外部落地不下发、不进订阅（要求服务器上所有在线机器都支持）"},
	{FeatureUsersDelta, "名单增量", "节点端版本不支持：名单每次整份重发，功能正常，只是流量与内存多一些"},
	{FeatureAccessV1, "访问留证", "节点端版本不支持：这台机器不上报访问留证，溯源里看不到经它的连接"},
	{FeatureAudit, "分流规则审计", "节点端版本不支持：这台机器不上报分流规则的命中次数，后台「安全 › 日志」的规则审计里不含经它的连接"},
}

// capabilityDNSList 是「DNS 托管商清单」这一项的代号（Hello.features 里 dns_providers_v1 标记加 dns: 前缀的那组，见 session_dns.go，不进 panelFeatures）。
const capabilityDNSList = "dns_providers"

// capabilitiesOf 按这条流实际协商的结果列出一台在线机器的能力。访问留证不看当前开关：节点声明了、这条流没协商上，
// 就是建流时面板没开（开关切换后这条流会重连重新协商，见 Sessions.RenegotiateAccess），这一项写面板的原因，不怪节点端。
func capabilitiesOf(f SessionTransportFacts) []CapabilityView {
	out := make([]CapabilityView, 0, len(nodeCapabilities)+1)
	for _, d := range nodeCapabilities {
		v := CapabilityView{Code: d.code, Label: d.label, Supported: slices.Contains(f.Features, d.code)}
		switch {
		case v.Supported:
		case d.code == FeatureAccessV1 && f.AccessOffered:
			v.Reason = "这条连接建立时面板没开访问留证，没协商这一项；开关打开后机器会重连，重新协商"
		default:
			v.Reason = d.missing
		}
		out = append(out, v)
	}
	dns := CapabilityView{Code: capabilityDNSList, Label: "DNS 托管商清单", Supported: f.DNSKnown}
	if !f.DNSKnown {
		dns.Reason = "旧版节点端没报自己认哪些 DNS-01 托管商：面板按都支持处理，选了它不认的托管商时证书会签不下来，要看节点日志"
	}
	return append(out, dns)
}
