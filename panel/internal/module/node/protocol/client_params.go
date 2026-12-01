package protocol

import (
	"fmt"
	"slices"
	"strings"
)

// 客户端专属参数：只进订阅文件，节点端不读。
//
// 键统一以 clientParamPrefix 开头。这样三处都能按前缀一刀切：校验先剥出来单独校验
// （内核校验器是严格解码，见到不认识的键就整份拒绝）、下发节点配置文档前剔除
// （buildNodeConfigDoc 调 StripClientParams）、订阅渲染按键名取值。
// 取值范围抄自 mihomo 文档（wiki.metacubex.one/config/proxies/*），渲染侧的字段名在
// subscription/render/clash.go，两边键名一一对应。
const clientParamPrefix = "client_"

type clientParamKind int

const (
	clientParamEnum clientParamKind = iota
	clientParamBool
	clientParamInt
)

type clientParam struct {
	Key      string
	Label    string
	Hint     string
	Kind     clientParamKind
	Enums    []string // Kind 为枚举时的取值
	Min, Max int      // Kind 为整数时的闭区间
	Labels   map[string]string
	ShowIf   map[string][]string // 表单里什么时候显示（同 FormField.ShowIf）
}

// muxClientParams 是 sing-mux 多路复用（mihomo 的 smux、sing-box 的 multiplex），VLESS / VMess /
// Trojan / Shadowsocks 共用；节点端自动认出三种复用与填充，所以只进订阅（pdnd kernel/singmux.go）。
// 用户 2026-11-10 定：填充做开关、默认关；连接数实测 h2mux 12–16 最好。
var muxClientParams = []clientParam{
	{Key: "client_mux_protocol", Label: "多路复用（客户端）", Kind: clientParamEnum,
		Enums:  []string{"h2mux", "smux", "yamux"},
		Labels: map[string]string{"": "关闭", "h2mux": "h2mux（推荐）"},
		Hint:   "只进订阅：Clash Meta、sing-box 客户端把多条连接合进少数几条 TCP，省掉每次握手。节点端自动识别，不用改节点。VLESS 开了流控（Vision）时不能开。"},
	{Key: "client_mux_max_connections", Label: "最大连接数", Kind: clientParamInt, Min: 1, Max: 64,
		ShowIf: map[string][]string{"client_mux_protocol": {"h2mux", "smux", "yamux"}},
		Hint:   "客户端最多建几条物理 TCP，流平摊在上面；h2mux 实测 12–16 最好。留空用客户端默认。"},
	{Key: "client_mux_padding", Label: "填充", Kind: clientParamBool,
		ShowIf: map[string][]string{"client_mux_protocol": {"h2mux", "smux", "yamux"}},
		Hint:   "开了客户端给开头几帧加随机填充，让流量特征不那么好认，多一点流量；不开也能连。"},
}

// clientParams 按协议列出开放的客户端参数。
var clientParams = map[string][]clientParam{
	"hysteria2": {
		{Key: "client_bbr_profile", Label: "BBR 档位（客户端）", Kind: clientParamEnum,
			Enums:  []string{"standard", "conservative", "aggressive"},
			Labels: map[string]string{"": "留空（standard）"},
			Hint:   "只进订阅，给 mihomo 客户端选 BBR 拥塞控制的激进程度；不填用客户端默认。仅在不设带宽（走 BBR）时有意义。"},
	},
	"tuic": {
		{Key: "client_udp_relay_mode", Label: "UDP 转发模式（客户端）", Kind: clientParamEnum,
			Enums:  []string{"native", "quic"},
			Labels: map[string]string{"": "留空（客户端默认）"},
			Hint:   "只进订阅。native 延迟低、quic 能穿过会丢 UDP 的网络；不懂就留空。"},
		{Key: "client_reduce_rtt", Label: "0-RTT（客户端）", Kind: clientParamBool,
			Hint: "只进订阅，让客户端用 0-RTT 更快建连，代价是重放风险稍高；需要服务端也开 0-RTT。"},
	},
	"anytls": {
		{Key: "client_idle_session_check_interval", Label: "空闲会话检查间隔（秒）", Kind: clientParamInt, Min: 1, Max: 3600,
			Hint: "只进订阅，mihomo 客户端多久检查一次空闲会话；留空用客户端默认（30）。"},
		{Key: "client_idle_session_timeout", Label: "空闲会话超时（秒）", Kind: clientParamInt, Min: 1, Max: 3600,
			Hint: "只进订阅，空闲超过这个时间的会话在检查时被关掉；留空用客户端默认（30）。"},
		{Key: "client_min_idle_session", Label: "最少保留空闲会话数", Kind: clientParamInt, Min: 0, Max: 64,
			Hint: "只进订阅，检查时至少保留几条空闲会话以便快速复用；留空用客户端默认（0）。"},
	},
	"mieru": {
		{Key: "client_multiplexing", Label: "多路复用（客户端）", Kind: clientParamEnum,
			Enums:  []string{"MULTIPLEXING_OFF", "MULTIPLEXING_LOW", "MULTIPLEXING_MIDDLE", "MULTIPLEXING_HIGH"},
			Labels: map[string]string{"": "留空（LOW）"},
			Hint:   "只进订阅，客户端把多少连接合并进一条底层连接；不懂就留空。"},
		{Key: "client_handshake_mode", Label: "握手模式（客户端）", Kind: clientParamEnum,
			Enums:  []string{"HANDSHAKE_STANDARD", "HANDSHAKE_NO_WAIT"},
			Labels: map[string]string{"": "留空（STANDARD）"},
			Hint:   "只进订阅。NO_WAIT 是 0-RTT 握手，更快但重放风险更高；不懂就留空。"},
	},
	"vless":       muxClientParams,
	"vmess":       muxClientParams,
	"trojan":      muxClientParams,
	"shadowsocks": append(slices.Clone(muxClientParams), ssUoTClientParam),
}

// ssUoTClientParam 是 Shadowsocks 的 UDP over TCP：客户端把 UDP 包装进 TCP 连接发，适合 UDP 被限速或丢包的网络。
// 节点端 pdnd 认 sing UoT（能力 ss_uot_v1），节点端不支持时面板在线路里去掉这项（node/service/ss_uot_gate.go），
// 客户端照常走原生 UDP。
var ssUoTClientParam = clientParam{Key: "client_udp_over_tcp", Label: "UDP over TCP（客户端）", Kind: clientParamBool,
	Hint: "只进订阅：Clash Meta、sing-box 客户端把 UDP 包在 TCP 里发，适合运营商限 UDP 的网络；代价是游戏、语音延迟略高。不能和多路复用同开。节点端版本不支持时自动不下发。"}

// StripClientParams 删掉配置文档里的客户端参数：它们只给订阅用，不该下发到节点。
func StripClientParams(doc map[string]any) {
	for k := range doc {
		if strings.HasPrefix(k, clientParamPrefix) {
			delete(doc, k)
		}
	}
}

// takeClientParams 把客户端参数从内核形状里取走并校验，返回错误字段（键用表单路径）。
// 协议没开放的 client_* 键会被一并剥掉并报错，不让它们漏进严格解码。
func takeClientParams(nodeType string, kernelShape map[string]any) map[string]string {
	allowed := map[string]clientParam{}
	for _, p := range clientParams[nodeType] {
		allowed[p.Key] = p
	}
	var fields map[string]string
	fail := func(key, msg string) {
		if fields == nil {
			fields = map[string]string{}
		}
		fields["protocol_config."+key] = msg
	}
	muxOn, uotOn := false, false
	for key, raw := range kernelShape {
		if !strings.HasPrefix(key, clientParamPrefix) {
			continue
		}
		delete(kernelShape, key)
		p, ok := allowed[key]
		if !ok {
			fail(key, "这个协议没有这项客户端参数")
			continue
		}
		if msg := p.check(raw); msg != "" {
			fail(key, msg)
			continue
		}
		if s, _ := raw.(string); key == "client_mux_protocol" && s != "" {
			muxOn = true
		}
		if b, _ := raw.(bool); key == ssUoTClientParam.Key && b {
			uotOn = true
		}
	}
	// 客户端（mihomo、sing-box）不许 Vision 流控与多路复用同开，订阅里写了整条代理导入失败。
	if flow, _ := kernelShape["flow"].(string); muxOn && nodeType == "vless" && strings.TrimSpace(flow) != "" {
		fail("client_mux_protocol", "VLESS 开了流控（Vision）时客户端不能用多路复用，先把流控关掉或把这项设为关闭")
	}
	// sing-box 的 Shadowsocks 出站开了 udp_over_tcp 就不建 multiplex（两项同写时多路复用被静默忽略），两项同开没有意义。
	if muxOn && uotOn {
		fail(ssUoTClientParam.Key, "开了多路复用时不能再开 UDP over TCP（多路复用本身已经带 UDP），先关掉其中一项")
	}
	return fields
}

func (p clientParam) check(raw any) string {
	switch p.Kind {
	case clientParamBool:
		if _, ok := raw.(bool); !ok {
			return "必须是 true 或 false"
		}
	case clientParamInt:
		n, ok := raw.(float64)
		if !ok || n != float64(int(n)) {
			return "必须是整数"
		}
		if int(n) < p.Min || int(n) > p.Max {
			return fmt.Sprintf("必须在 %d 到 %d 之间", p.Min, p.Max)
		}
	default:
		s, ok := raw.(string)
		if !ok || (s != "" && !slices.Contains(p.Enums, s)) {
			return "取值必须是 " + strings.Join(p.Enums, " / ") + " 之一"
		}
	}
	return ""
}

// withClientParams 给开放了客户端参数的协议补上 schema 属性（允许的键、枚举、类型、说明）。
func withClientParams(s Schema) Schema {
	params := clientParams[s.NodeType]
	if len(params) == 0 {
		return s
	}
	s.AllowedProperties = append([]string(nil), s.AllowedProperties...)
	enums := make(map[string][]string, len(s.Enums)+len(params))
	for k, v := range s.Enums {
		enums[k] = v
	}
	types := make(map[string]string, len(s.PropertyTypes)+len(params))
	for k, v := range s.PropertyTypes {
		types[k] = v
	}
	hints := cloneStringMap(s.Hints)
	for _, p := range params {
		s.AllowedProperties = append(s.AllowedProperties, p.Key)
		switch p.Kind {
		case clientParamEnum:
			enums[p.Key] = append([]string(nil), p.Enums...)
		case clientParamBool:
			types[p.Key] = "boolean"
		case clientParamInt:
			types[p.Key] = "number"
		}
		hints[p.Key] = p.Hint
	}
	s.Enums, s.PropertyTypes, s.Hints = enums, types, hints
	return s
}

// clientParamFields 是这些参数在表单里的字段（都是高级参数，默认折叠）。
func clientParamFields(nodeType string) []FormField {
	var out []FormField
	for _, p := range clientParams[nodeType] {
		f := FormField{Path: p.Key, Label: p.Label, Advanced: true, OptionLabels: p.Labels, ShowIf: p.ShowIf}
		if p.Kind == clientParamInt {
			f.Placeholder = "留空用客户端默认"
		}
		out = append(out, f)
	}
	return out
}
