package render

import "strconv"

// 客户端专属参数（面板 protocol/client_params.go 定义，键都以 client_ 开头）：
// 节点端不读，只在这里翻成 mihomo 的字段。键名两边一一对应，取值范围由面板保存时校验过。
var clashClientParams = map[string][]clashClientParam{
	"hysteria2": {{"client_bbr_profile", "bbr-profile", paramString}},
	"tuic": {
		{"client_udp_relay_mode", "udp-relay-mode", paramString},
		{"client_reduce_rtt", "reduce-rtt", paramBool},
	},
	"anytls": {
		{"client_idle_session_check_interval", "idle-session-check-interval", paramInt},
		{"client_idle_session_timeout", "idle-session-timeout", paramInt},
		{"client_min_idle_session", "min-idle-session", paramInt},
	},
	"mieru": {
		{"client_multiplexing", "multiplexing", paramString},
		{"client_handshake_mode", "handshake-mode", paramString},
	},
}

type clashParamKind int

const (
	paramString clashParamKind = iota
	paramBool
	paramInt
)

type clashClientParam struct {
	cfgKey, clashKey string
	kind             clashParamKind
}

// setClashClientParams 把配置里填了的客户端参数写进代理；没填的不写，交给客户端默认值。
func setClashClientParams(p map[string]any, nodeType string, cfg map[string]any) {
	if mux := muxOptions(nodeType, cfg); mux != nil {
		smux := map[string]any{"enabled": true, "protocol": mux.protocol}
		if mux.maxConnections > 0 {
			smux["max-connections"] = mux.maxConnections
		}
		if mux.padding {
			smux["padding"] = true
		}
		p["smux"] = smux
	}
	// Shadowsocks 的 UDP over TCP：UDP 包装进 TCP 连接走（节点端 pdnd 认 sing UoT v2，能力 ss_uot_v1；
	// 节点端不支持时面板在线路里就把这项去掉了，见 node/service/ss_uot_gate.go）。
	if nodeType == "shadowsocks" && ssUDPOverTCP(cfg) {
		p["udp-over-tcp"] = true
		p["udp-over-tcp-version"] = 2
	}
	for _, cp := range clashClientParams[nodeType] {
		raw, ok := cfg[cp.cfgKey]
		if !ok {
			continue
		}
		switch cp.kind {
		case paramString:
			if s, _ := raw.(string); s != "" {
				p[cp.clashKey] = s
			}
		case paramBool:
			if b, isBool := raw.(bool); isBool && b {
				p[cp.clashKey] = true
			}
		case paramInt:
			if f, isNum := raw.(float64); isNum {
				p[cp.clashKey] = int(f)
			}
		}
	}
}

// ssUDPOverTCP 报告 Shadowsocks 节点开了客户端 UDP over TCP（client_udp_over_tcp）。开了多路复用时不算：
// sing-box 开了 UoT 就静默忽略多路复用，多路复用本身已经带 UDP，留多路复用。保存时已拒绝两项同开，这里兜住已有数据。
func ssUDPOverTCP(cfg map[string]any) bool {
	b, _ := cfg["client_udp_over_tcp"].(bool)
	return b && muxOptions("shadowsocks", cfg) == nil
}

// setSingboxAnyTLSIdle 把 AnyTLS 的空闲会话参数写进 sing-box 出站（时长字段是带单位的字符串）。
func setSingboxAnyTLSIdle(o map[string]any, cfg map[string]any) {
	for key, field := range map[string]string{
		"client_idle_session_check_interval": "idle_session_check_interval",
		"client_idle_session_timeout":        "idle_session_timeout",
	} {
		if f, ok := cfg[key].(float64); ok {
			o[field] = strconv.Itoa(int(f)) + "s"
		}
	}
	if f, ok := cfg["client_min_idle_session"].(float64); ok {
		o["min_idle_session"] = int(f)
	}
}

// 多路复用（面板 protocol/client_params.go 的 client_mux_*）：节点端 pdnd 用 sing-mux 收，
// mihomo 的 smux 与 sing-box 的 multiplex 是同一份实现。
type muxOpts struct {
	protocol       string
	maxConnections int
	padding        bool
}

// muxOptions 取节点开的多路复用；没开、协议不在名单里，或 VLESS 开了 Vision 流控（客户端不许同开，
// 面板保存时已拒，这里再挡一次）时返回 nil。
func muxOptions(nodeType string, cfg map[string]any) *muxOpts {
	switch nodeType {
	case "vless", "vmess", "trojan", "shadowsocks":
	default:
		return nil
	}
	protocol, _ := cfg["client_mux_protocol"].(string)
	switch protocol {
	case "h2mux", "smux", "yamux":
	default:
		return nil
	}
	if flow, _ := cfg["flow"].(string); nodeType == "vless" && flow != "" {
		return nil
	}
	o := &muxOpts{protocol: protocol}
	if f, ok := cfg["client_mux_max_connections"].(float64); ok && f >= 1 {
		o.maxConnections = int(f)
	}
	o.padding, _ = cfg["client_mux_padding"].(bool)
	return o
}

// setSingboxMultiplex 把多路复用写进 sing-box 出站的 multiplex 段。
func setSingboxMultiplex(o map[string]any, nodeType string, cfg map[string]any) {
	mux := muxOptions(nodeType, cfg)
	if mux == nil {
		return
	}
	m := map[string]any{"enabled": true, "protocol": mux.protocol}
	if mux.maxConnections > 0 {
		m["max_connections"] = mux.maxConnections
	}
	if mux.padding {
		m["padding"] = true
	}
	o["multiplex"] = m
}
