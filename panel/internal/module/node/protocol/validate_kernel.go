package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
)

var errDuplicateJSONKey = errors.New("duplicate JSON object key")

// hy3CapNames 是 HY3 能力协商认的名字，与 pdnd internal/nativewire/hy3 的 capNames 同口径。
// 面板先挡拼错的名字，免得改到节点上才发现启动失败。
var hy3CapNames = []string{"adaptive-cc", "obfs2", "fec", "mp", "portpool", "tcp-fallback"}

// hysteria2MaxClientCapMbps 与 pdnd kernel/hysteria2.go 的上限同值。
const hysteria2MaxClientCapMbps = 1_000_000

// hy3CapsProblem 校验逗号分隔的能力名，空串合法（不协商）。
func hy3CapsProblem(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	for _, part := range strings.Split(value, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			return "HY3 能力列表里有空项，请去掉多余的逗号"
		}
		if !containsString(hy3CapNames, name) {
			return "未知的 HY3 能力：" + name
		}
	}
	return ""
}

// hy3CapsDependencyProblem 查能力之间的前提（与 pdnd kernel/hysteria2.go 同口径）：
// portpool 要有跳跃端口可分；obfs2 由混淆类型开，只写在能力里等于谎报。
func hy3CapsDependencyProblem(caps string, hopPorts json.RawMessage, obfs map[string]any) string {
	has := func(name string) bool {
		for _, part := range strings.Split(caps, ",") {
			if strings.TrimSpace(part) == name {
				return true
			}
		}
		return false
	}
	if has("portpool") {
		var ports string
		if json.Unmarshal(hopPorts, &ports) != nil || strings.TrimSpace(ports) == "" {
			return "端口池（portpool）要先填端口跳跃范围"
		}
	}
	if has("obfs2") {
		typ, _ := obfs["type"].(string)
		if !strings.EqualFold(strings.TrimSpace(typ), "obfs2") {
			return "obfs2 在「混淆类型」里选，不用写进能力协商"
		}
	}
	return ""
}

// validateKernelShape 校验一次协议写入。未填协议类型的草稿返回 version 0；
// 已填的必须是当前服务端 schema。
func validateKernelShape(nodeType string, port int, raw json.RawMessage) (int, map[string]string) {
	fields := map[string]string{}
	nodeType = CanonicalType(nodeType)
	if nodeType == "" {
		return 0, fields
	}
	if port < 1 || port > 65535 {
		fields["server_port"] = "端口必须在 1–65535 之间"
	}
	if !containsString(stableTypes[:], nodeType) {
		fields["node_type"] = "不支持的协议类型"
		return 0, fields
	}

	switch nodeType {
	case "shadowsocks":
		var cfg struct {
			Method string `json:"method"`
		}
		if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
			setProtocolObjectError(fields, err, "必须是仅包含 method 的 JSON 对象")
		} else if !containsString(shadowsocksMethods, cfg.Method) {
			fields["protocol_config.method"] = "不支持的 Shadowsocks 加密方法"
		}
	case "socks", "http", "naive":
		var cfg struct {
			Network  string `json:"network"`
			TLS      bool   `json:"tls"`
			CertPath string `json:"cert_path"`
			KeyPath  string `json:"key_path"`
			CertMode string `json:"cert_mode"`
			Security string `json:"security"`
			// 只有 naive 有回落：非 CONNECT 请求与认证失败反代到这里。
			Fallback *string `json:"fallback"`
		}
		if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
			setProtocolObjectError(fields, err, "SOCKS/HTTP 配置包含不支持的字段或类型")
			break
		}
		acme := certModeOf(fields, cfg.CertMode, cfg.CertPath, cfg.KeyPath)
		if cfg.Fallback != nil {
			if nodeType != "naive" {
				fields["protocol_config.fallback"] = "只有 Naive、Trojan、AnyTLS、VLESS 支持回落"
			} else {
				validateProbeFallback(fields, *cfg.Fallback)
			}
		}
		network := strings.ToLower(strings.TrimSpace(cfg.Network))
		if network == "" {
			network = "tcp"
		}
		if nodeType == "http" && network != "tcp" {
			fields["protocol_config.network"] = "Native HTTP 仅支持 TCP"
		}
		if nodeType == "socks" && network != "tcp" && network != "udp" {
			fields["protocol_config.network"] = "Native SOCKS 仅支持 TCP 或 UDP"
		}
		if nodeType == "naive" && network != "tcp" {
			fields["protocol_config.network"] = "Native Naive 仅支持 TCP"
		}
		security := strings.ToLower(strings.TrimSpace(cfg.Security))
		if security != "" && security != "none" {
			fields["protocol_config.security"] = "Native 代理仅支持 security=none"
		}
		if nodeType == "naive" && !cfg.TLS {
			fields["protocol_config.tls"] = "Naive 必须启用 TLS"
		}
		if (strings.TrimSpace(cfg.CertPath) == "") != (strings.TrimSpace(cfg.KeyPath) == "") {
			fields["protocol_config.cert_path"] = "cert_path 和 key_path 必须同时提供"
		}
		if cfg.TLS && !acme && (strings.TrimSpace(cfg.CertPath) == "" || strings.TrimSpace(cfg.KeyPath) == "") {
			fields["protocol_config.tls"] = "启用 TLS 时必须提供 cert_path 和 key_path"
		}
		if nodeType == "naive" && !acme && (strings.TrimSpace(cfg.CertPath) == "" || strings.TrimSpace(cfg.KeyPath) == "") {
			fields["protocol_config.cert_path"] = "Naive TLS 必须提供 cert_path 和 key_path"
		}
	case "mieru":
		var cfg struct {
			Transport string `json:"transport"`
		}
		if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
			setProtocolObjectError(fields, err, "Mieru 配置包含不支持的字段或类型")
			break
		}
		transport := strings.ToLower(strings.TrimSpace(cfg.Transport))
		if transport != "" && transport != "tcp" && transport != "udp" {
			fields["protocol_config.transport"] = "Mieru 仅支持 transport=tcp 或 udp"
		}
	case "shadowtls":
		var cfg struct {
			Network         string          `json:"network"`
			Version         json.RawMessage `json:"version"`
			Password        string          `json:"password"`
			Server          string          `json:"server"`
			HandshakeServer string          `json:"handshake_server"`
			ServerPort      json.RawMessage `json:"server_port"`
			Method          string          `json:"method"`
			Strict          bool            `json:"strict"`
			WildcardSNI     string          `json:"wildcard_sni"`
		}
		if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
			setProtocolObjectError(fields, err, "ShadowTLS 配置包含不支持的字段或类型")
			break
		}
		if network := strings.ToLower(strings.TrimSpace(cfg.Network)); network != "" && network != "tcp" {
			fields["protocol_config.network"] = "ShadowTLS 仅支持 TCP"
		}
		if len(bytes.TrimSpace(cfg.Version)) > 0 && !bytes.Equal(bytes.TrimSpace(cfg.Version), []byte("null")) {
			if version, ok := protocolJSONIntFromRaw(cfg.Version); !ok || version != 3 {
				fields["protocol_config.version"] = "ShadowTLS 仅支持 version=3"
			}
		}
		if strings.TrimSpace(cfg.Password) == "" {
			fields["protocol_config.password"] = "ShadowTLS 必须提供外层密码"
		}
		server := firstNonEmpty(cfg.Server, cfg.HandshakeServer)
		if server == "" {
			fields["protocol_config.server"] = "ShadowTLS 必须提供握手服务器"
		} else {
			validateShadowTLSServer(fields, server, cfg.ServerPort)
		}
		if method := strings.ToLower(strings.TrimSpace(cfg.Method)); method != "" && !containsString(shadowsocksAEADMethods, method) {
			fields["protocol_config.method"] = "ShadowTLS 仅支持当前 NativeCore 的 Shadowsocks 方法"
		}
		if ws := strings.ToLower(strings.TrimSpace(cfg.WildcardSNI)); ws != "" && ws != "off" && ws != "authed" && ws != "all" {
			fields["protocol_config.wildcard_sni"] = "通配 SNI 只能是 off、authed 或 all"
		}
	case "fless":
		validateFlessKernel(fields, port, raw)
	case "fraw":
		validateFrawKernel(fields, raw)
	case "hysteria2", "hy3":
		var cfg struct {
			Hy3Mode               string          `json:"hy3_mode"`
			Network               string          `json:"network"`
			CertPath              string          `json:"cert_path"`
			KeyPath               string          `json:"key_path"`
			CertMode              string          `json:"cert_mode"`
			Obfs                  map[string]any  `json:"obfs"`
			IgnoreClientBandwidth bool            `json:"ignore_client_bandwidth"`
			UpMbps                json.RawMessage `json:"up_mbps"`
			DownMbps              json.RawMessage `json:"down_mbps"`
			UDPTimeout            json.RawMessage `json:"udp_timeout"`
			HopPorts              json.RawMessage `json:"hop_ports"`
			HopInterval           json.RawMessage `json:"hop_interval"`
			ClientBandwidthCap    json.RawMessage `json:"bandwidth_cap_mbps"`
			AdaptiveBrutal        bool            `json:"adaptive_brutal"`
			Hy3Caps               string          `json:"hy3_caps"`
		}
		if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
			setProtocolObjectError(fields, err, "Hysteria2 配置包含不支持的字段或类型")
			break
		}
		acme := certModeOf(fields, cfg.CertMode, cfg.CertPath, cfg.KeyPath)
		if network := strings.ToLower(strings.TrimSpace(cfg.Network)); network != "" && network != "udp" {
			fields["protocol_config.network"] = "Hysteria2 仅支持 UDP"
		}
		validateHY3Mode(fields, nodeType, cfg.Hy3Mode, cfg.Obfs)
		if !acme && strings.TrimSpace(cfg.CertPath) == "" {
			fields["protocol_config.cert_path"] = "Hysteria2 必须提供 cert_path"
		}
		if !acme && strings.TrimSpace(cfg.KeyPath) == "" {
			fields["protocol_config.key_path"] = "Hysteria2 必须提供 key_path"
		}
		validateHysteria2Int(fields, "up_mbps", cfg.UpMbps)
		validateHysteria2Int(fields, "down_mbps", cfg.DownMbps)
		if cfg.IgnoreClientBandwidth && (hysteria2IntPositive(cfg.UpMbps) || hysteria2IntPositive(cfg.DownMbps)) {
			// 与 sing-box 同口径：带宽上限只对 Brutal 有意义，强制 BBR 时不能再填（pdnd 同样拒绝）。
			fields["protocol_config.ignore_client_bandwidth"] = "强制 BBR 时不能再填上下行带宽，请清空带宽或关掉强制 BBR"
		}
		validateHysteria2Timeout(fields, "udp_timeout", cfg.UDPTimeout)
		validateHysteria2HopPorts(fields, "hop_ports", cfg.HopPorts, port)
		validateHysteria2HopInterval(fields, "hop_interval", cfg.HopInterval)
		// 客户端带宽上限：服务端只认这个值（客户端声明的更高也不采用），与强制 BBR 互斥。
		validateHysteria2Int(fields, "bandwidth_cap_mbps", cfg.ClientBandwidthCap)
		if mbps, ok := hysteria2IntValue(cfg.ClientBandwidthCap); ok && mbps > hysteria2MaxClientCapMbps {
			fields["protocol_config.bandwidth_cap_mbps"] = "客户端带宽上限不能超过 1000000 Mbps"
		}
		if cfg.IgnoreClientBandwidth && hysteria2IntPositive(cfg.ClientBandwidthCap) {
			fields["protocol_config.bandwidth_cap_mbps"] = "强制 BBR 时不能设客户端带宽上限，请清空上限或关掉强制 BBR"
		}
		if cfg.AdaptiveBrutal && cfg.IgnoreClientBandwidth {
			fields["protocol_config.adaptive_brutal"] = "自适应 Brutal 与强制 BBR 不能同时开：前者按实测丢包调速率，后者忽略客户端带宽"
		}
		if problem := hy3CapsProblem(cfg.Hy3Caps); problem != "" {
			fields["protocol_config.hy3_caps"] = problem
		} else if problem := hy3CapsDependencyProblem(cfg.Hy3Caps, cfg.HopPorts, cfg.Obfs); problem != "" {
			fields["protocol_config.hy3_caps"] = problem
		}
		if cfg.Obfs != nil {
			typ, _ := cfg.Obfs["type"].(string)
			typ = strings.ToLower(strings.TrimSpace(typ))
			if typ != "salamander" && typ != "obfs2" {
				fields["protocol_config.obfs"] = "Hysteria2 只支持 salamander 或 obfs2 混淆"
			} else if password, _ := cfg.Obfs["password"].(string); strings.TrimSpace(password) == "" {
				fields["protocol_config.obfs"] = typ + " 混淆必须提供 password"
			}
		}
	case "juicity":
		var cfg struct {
			Network           string `json:"network"`
			CertPath          string `json:"cert_path"`
			KeyPath           string `json:"key_path"`
			CertMode          string `json:"cert_mode"`
			CongestionControl string `json:"congestion_control"`
		}
		if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
			setProtocolObjectError(fields, err, "Juicity 配置包含不支持的字段或类型")
			break
		}
		acme := certModeOf(fields, cfg.CertMode, cfg.CertPath, cfg.KeyPath)
		if network := strings.ToLower(strings.TrimSpace(cfg.Network)); network != "" && network != "udp" {
			fields["protocol_config.network"] = "Juicity 仅支持 UDP"
		}
		if !acme && strings.TrimSpace(cfg.CertPath) == "" {
			fields["protocol_config.cert_path"] = "Juicity 必须提供 cert_path"
		}
		if !acme && strings.TrimSpace(cfg.KeyPath) == "" {
			fields["protocol_config.key_path"] = "Juicity 必须提供 key_path"
		}
		if cc := strings.ToLower(strings.TrimSpace(cfg.CongestionControl)); cc != "" && !containsString([]string{"cubic", "new_reno", "bbr"}, cc) {
			fields["protocol_config.congestion_control"] = "Juicity 仅支持 cubic、new_reno 或 bbr"
		}
	case "tuic":
		var cfg struct {
			Network           string          `json:"network"`
			CertPath          string          `json:"cert_path"`
			KeyPath           string          `json:"key_path"`
			CertMode          string          `json:"cert_mode"`
			CongestionControl string          `json:"congestion_control"`
			AuthTimeout       json.RawMessage `json:"auth_timeout"`
			Heartbeat         json.RawMessage `json:"heartbeat"`
			UDPTimeout        json.RawMessage `json:"udp_timeout"`
			ZeroRTT           bool            `json:"zero_rtt"`
			// 刻意没有 udp_over_stream：它是客户端侧的 UDP 中继模式选择，
			// 服务端两种都收，入站没有对应的开关。字段不在这里，
			// decodeStrictProtocolObject 会把它判成不支持的字段直接拒掉——
			// 那比存下来然后被节点端忽略要好。
		}
		if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
			setProtocolObjectError(fields, err, "TUIC 配置包含不支持的字段或类型")
			break
		}
		acme := certModeOf(fields, cfg.CertMode, cfg.CertPath, cfg.KeyPath)
		if network := strings.ToLower(strings.TrimSpace(cfg.Network)); network != "" && network != "udp" {
			fields["protocol_config.network"] = "TUIC 仅支持 UDP"
		}
		if !acme && strings.TrimSpace(cfg.CertPath) == "" {
			fields["protocol_config.cert_path"] = "TUIC 必须提供 cert_path"
		}
		if !acme && strings.TrimSpace(cfg.KeyPath) == "" {
			fields["protocol_config.key_path"] = "TUIC 必须提供 key_path"
		}
		if cc := strings.ToLower(strings.TrimSpace(cfg.CongestionControl)); cc != "" && !containsString([]string{"cubic", "new_reno", "bbr"}, cc) {
			fields["protocol_config.congestion_control"] = "TUIC 仅支持 cubic、new_reno 或 bbr"
		}
		validateHysteria2Timeout(fields, "auth_timeout", cfg.AuthTimeout)
		validateHysteria2Timeout(fields, "heartbeat", cfg.Heartbeat)
		validateHysteria2Timeout(fields, "udp_timeout", cfg.UDPTimeout)
	case "anytls":
		var cfg struct {
			Network       string          `json:"network"`
			TLS           bool            `json:"tls"`
			CertPath      string          `json:"cert_path"`
			KeyPath       string          `json:"key_path"`
			CertMode      string          `json:"cert_mode"`
			PaddingScheme json.RawMessage `json:"padding_scheme"`
			// 客户端 uTLS 指纹（表单 utls），只进订阅；节点端不读。
			Fingerprint string `json:"fingerprint"`
			Fallback    string `json:"fallback"`

			// security=reality 时的 REALITY 参数；缺省（证书 TLS）这些都不填。
			Security    string   `json:"security"`
			Dest        string   `json:"dest"`
			ServerNames []string `json:"server_names"`
			PrivateKey  string   `json:"private_key"`
			PublicKey   string   `json:"public_key"`
			ShortIDs    []string `json:"short_ids"`
		}
		if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
			setProtocolObjectError(fields, err, "AnyTLS 配置包含不支持的字段或类型")
			break
		}
		acme := certModeOf(fields, cfg.CertMode, cfg.CertPath, cfg.KeyPath)
		validateFingerprint(fields, cfg.Fingerprint)
		validateProbeFallback(fields, cfg.Fallback)
		if network := strings.ToLower(strings.TrimSpace(cfg.Network)); network != "" && network != "tcp" {
			fields["protocol_config.network"] = "AnyTLS 仅支持 TCP"
		}
		validateAnyTLSPadding(fields, cfg.PaddingScheme)
		switch strings.ToLower(strings.TrimSpace(cfg.Security)) {
		case "reality":
			// REALITY 与证书 TLS 是两条路：同时留着证书来源，节点端起哪个全看实现细节。
			if cfg.TLS {
				fields["protocol_config.tls"] = "security=reality 时 tls 必须为 false"
			}
			if strings.TrimSpace(cfg.CertMode) != "" {
				fields["protocol_config.cert_mode"] = "REALITY 不使用证书：不要选证书来源"
			}
			if strings.TrimSpace(cfg.CertPath) != "" || strings.TrimSpace(cfg.KeyPath) != "" {
				fields["protocol_config.cert_path"] = "REALITY 不使用证书：不要填 cert_path / key_path"
			}
			validateRealityFields(fields, cfg.Dest, cfg.ServerNames, cfg.PrivateKey, cfg.PublicKey, cfg.ShortIDs)
		case "", "none":
			if strings.TrimSpace(cfg.Dest) != "" || len(cfg.ServerNames) > 0 || strings.TrimSpace(cfg.PrivateKey) != "" ||
				strings.TrimSpace(cfg.PublicKey) != "" || len(cfg.ShortIDs) > 0 {
				fields["protocol_config.security"] = "填了 REALITY 参数却没有选 security=reality"
			}
			if (strings.TrimSpace(cfg.CertPath) == "") != (strings.TrimSpace(cfg.KeyPath) == "") {
				fields["protocol_config.cert_path"] = "cert_path 和 key_path 必须同时提供"
			}
			if cfg.TLS && !acme && (strings.TrimSpace(cfg.CertPath) == "" || strings.TrimSpace(cfg.KeyPath) == "") {
				fields["protocol_config.tls"] = "启用 AnyTLS TLS 时必须提供 cert_path 和 key_path"
			}
		default:
			fields["protocol_config.security"] = "AnyTLS 的 security 只能留空（证书 TLS）或 reality"
		}
	case "trojan":
		var cfg struct {
			Network         string   `json:"network"`
			TLS             *bool    `json:"tls"`
			Path            string   `json:"path"`
			WSPath          string   `json:"ws_path"`
			Host            string   `json:"host"`
			GRPCPath        string   `json:"grpc_path"`
			GRPCServiceName string   `json:"grpc_service_name"`
			Security        string   `json:"security"`
			Dest            string   `json:"dest"`
			ServerNames     []string `json:"server_names"`
			PrivateKey      string   `json:"private_key"`
			PublicKey       string   `json:"public_key"`
			ShortIDs        []string `json:"short_ids"`
			Fingerprint     string   `json:"fingerprint"`
			CertPath        string   `json:"cert_path"`
			KeyPath         string   `json:"key_path"`
			CertMode        string   `json:"cert_mode"`

			// mKCP 及其掩码，全部可选。
			MTU              json.RawMessage `json:"mtu"`
			TTI              json.RawMessage `json:"tti"`
			UplinkCapacity   json.RawMessage `json:"uplink_capacity"`
			DownlinkCapacity json.RawMessage `json:"downlink_capacity"`
			Congestion       bool            `json:"congestion"`
			ReadBufferSize   json.RawMessage `json:"read_buffer_size"`
			WriteBufferSize  json.RawMessage `json:"write_buffer_size"`
			Mask             string          `json:"mask"`
			MaskPassword     string          `json:"mask_password"`

			// 认证失败的回落目标，只在 tcp 上生效。
			Fallback string `json:"fallback"`
		}
		if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
			setProtocolObjectError(fields, err, "Trojan 配置包含不支持的字段或类型")
			break
		}
		acme := certModeOf(fields, cfg.CertMode, cfg.CertPath, cfg.KeyPath)
		validateFingerprint(fields, cfg.Fingerprint)
		validateProbeFallback(fields, cfg.Fallback)
		validateTrojanFallbackNetwork(fields, cfg.Fallback, cfg.Network)
		validateMKCPConfig(fields, cfg.Network, cfg.MTU, cfg.TTI,
			cfg.UplinkCapacity, cfg.DownlinkCapacity,
			cfg.ReadBufferSize, cfg.WriteBufferSize)
		validateMKCPMask(fields, cfg.Network, cfg.Mask, cfg.MaskPassword, cfg.MTU)
		network := strings.ToLower(strings.TrimSpace(cfg.Network))
		if network == "" {
			network = "tcp"
		}
		if !containsString([]string{"tcp", "ws", "httpupgrade", "grpc", "h2", "mkcp"}, network) {
			fields["protocol_config.network"] = "Native Trojan 仅支持 tcp、ws、httpupgrade、grpc、h2、mkcp"
		}
		if strings.ContainsAny(cfg.Host, "\r\n") {
			fields["protocol_config.host"] = "host 不能包含换行或控制字符"
		}
		if network == "ws" || network == "httpupgrade" || network == "h2" {
			validateHTTPTransportPath(fields, "path", firstNonEmpty(cfg.WSPath, cfg.Path))
		}
		if network == "grpc" {
			if cfg.GRPCPath != "" && (len(cfg.GRPCPath) > 512 || !strings.HasPrefix(cfg.GRPCPath, "/") || strings.ContainsAny(cfg.GRPCPath, "\r\n")) {
				fields["protocol_config.grpc_path"] = "grpc_path 必须以 / 开头且不超过 512 字符"
			}
			if strings.ContainsAny(cfg.GRPCServiceName, "\r\n") {
				fields["protocol_config.grpc_service_name"] = "grpc_service_name 不能包含换行或控制字符"
			}
		}
		if cfg.TLS == nil {
			fields["protocol_config.tls"] = "Trojan 必须显式设置 tls=true 或 security=reality"
		}
		security := strings.ToLower(strings.TrimSpace(cfg.Security))
		switch security {
		case "", "none":
			if cfg.TLS == nil || !*cfg.TLS {
				fields["protocol_config.tls"] = "Trojan 普通传输必须启用 tls"
			}
			if (strings.TrimSpace(cfg.CertPath) == "") != (strings.TrimSpace(cfg.KeyPath) == "") {
				fields["protocol_config.cert_path"] = "cert_path 和 key_path 必须同时提供"
			} else if !acme && (strings.TrimSpace(cfg.CertPath) == "" || strings.TrimSpace(cfg.KeyPath) == "") {
				fields["protocol_config.cert_path"] = "Trojan TLS 必须提供 cert_path 和 key_path"
			}
		case "reality":
			if cfg.TLS != nil && *cfg.TLS {
				fields["protocol_config.tls"] = "security=reality 时 tls 必须为 false"
			}
			if network != "tcp" {
				fields["protocol_config.security"] = "Native Trojan REALITY 目前仅支持 tcp"
			}
			validateRealityFields(fields, cfg.Dest, cfg.ServerNames, cfg.PrivateKey, cfg.PublicKey, cfg.ShortIDs)
		default:
			fields["protocol_config.security"] = "Trojan 仅支持 none 或 reality"
		}
	case "vless", "vmess":
		var cfg struct {
			Network              string            `json:"network"`
			TLS                  bool              `json:"tls"`
			Path                 string            `json:"path"`
			WSPath               string            `json:"ws_path"`
			Host                 string            `json:"host"`
			GRPCPath             string            `json:"grpc_path"`
			GRPCServiceName      string            `json:"grpc_service_name"`
			Mode                 string            `json:"mode"`
			Headers              map[string]string `json:"headers"`
			MaxEachPostBytes     json.RawMessage   `json:"sc_max_each_post_bytes"`
			MinPostsIntervalMS   json.RawMessage   `json:"sc_min_posts_interval_ms"`
			MaxBufferedPosts     json.RawMessage   `json:"sc_max_buffered_posts"`
			StreamUpServerSecs   json.RawMessage   `json:"sc_stream_up_server_secs"`
			SessionPlacement     string            `json:"session_placement"`
			SessionKey           string            `json:"session_key"`
			SeqPlacement         string            `json:"seq_placement"`
			SeqKey               string            `json:"seq_key"`
			UplinkHTTPMethod     string            `json:"uplink_http_method"`
			UplinkDataPlacement  string            `json:"uplink_data_placement"`
			UplinkDataKey        string            `json:"uplink_data_key"`
			UplinkChunkSize      json.RawMessage   `json:"uplink_chunk_size"`
			ServerMaxHeaderBytes json.RawMessage   `json:"server_max_header_bytes"`
			CertPath             string            `json:"cert_path"`
			KeyPath              string            `json:"key_path"`
			CertMode             string            `json:"cert_mode"`

			// REALITY。它是 TLS 之外的另一条路：借用真实站点的握手，服务端只要一对
			// x25519 密钥，不碰证书。普通 TLS（tls=true）要证书，来源同 Trojan：
			// cert_mode=acme 自动申请，或 cert_path + key_path 手填。
			Security    string   `json:"security"`
			Dest        string   `json:"dest"`
			ServerNames []string `json:"server_names"`
			PrivateKey  string   `json:"private_key"`
			PublicKey   string   `json:"public_key"`
			ShortIDs    []string `json:"short_ids"`
			Fingerprint string   `json:"fingerprint"`
			Flow        string   `json:"flow"`

			// mKCP。字段名跟随 xray 的 kcpSettings，从客户端配置里抄过来能用。
			// 全部可选——不填就是内核那边的默认值。
			MTU              json.RawMessage `json:"mtu"`
			TTI              json.RawMessage `json:"tti"`
			UplinkCapacity   json.RawMessage `json:"uplink_capacity"`
			DownlinkCapacity json.RawMessage `json:"downlink_capacity"`
			Congestion       bool            `json:"congestion"`
			ReadBufferSize   json.RawMessage `json:"read_buffer_size"`
			WriteBufferSize  json.RawMessage `json:"write_buffer_size"`
			Mask             string          `json:"mask"`
			MaskPassword     string          `json:"mask_password"`

			// 认证失败的回落目标：只有 VLESS 有（pdnd vless.go 在 tcp 承载上读），
			// VMess 没有。
			Fallback string `json:"fallback"`
		}
		// xboard 的 tls 三态里 0 / 1 / 2 已在翻译时换成 tls 布尔与 security；走到这里
		// 还是数字的只可能是乱填的值。先拦下来给一句看得懂的话，否则严格
		// 解码会把它当成「布尔类型不对」，报一长串字段名。
		if _, numeric := numericTLSValue(raw); numeric {
			fields["protocol_config.tls"] = "tls 只能是 0（不加密）、1（普通 TLS）或 2（REALITY，仅 VLESS）"
			break
		}
		if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
			setProtocolObjectError(fields, err,
				"仅支持 network、tls、security、dest、server_names、"+
					"private_key、public_key、short_ids、fingerprint、flow、"+
					"cert_mode、cert_path、key_path、"+
					"mtu、tti、uplink_capacity、downlink_capacity、congestion、"+
					"read_buffer_size、write_buffer_size、mask、mask_password")
			break
		}
		acme := certModeOf(fields, cfg.CertMode, cfg.CertPath, cfg.KeyPath)
		validateMKCPConfig(fields, cfg.Network, cfg.MTU, cfg.TTI,
			cfg.UplinkCapacity, cfg.DownlinkCapacity,
			cfg.ReadBufferSize, cfg.WriteBufferSize)
		validateMKCPMask(fields, cfg.Network, cfg.Mask, cfg.MaskPassword, cfg.MTU)
		validateNativeStreamConfig(fields, nodeType, cfg.Network, cfg.Path, cfg.WSPath,
			cfg.Host, cfg.GRPCPath, cfg.GRPCServiceName, cfg.Mode, cfg.Headers,
			cfg.MaxEachPostBytes, cfg.MinPostsIntervalMS, cfg.MaxBufferedPosts,
			cfg.StreamUpServerSecs, cfg.SessionPlacement, cfg.SeqPlacement,
			cfg.UplinkHTTPMethod, cfg.UplinkDataPlacement, cfg.UplinkChunkSize,
			cfg.ServerMaxHeaderBytes)
		if strings.EqualFold(strings.TrimSpace(cfg.Network), "xhttp-h3") && (nodeType == "vmess" || strings.TrimSpace(cfg.Security) == "" || strings.EqualFold(strings.TrimSpace(cfg.Security), "none")) &&
			(strings.TrimSpace(cfg.CertPath) == "" || strings.TrimSpace(cfg.KeyPath) == "") {
			fields["protocol_config.cert_path"] = "xhttp-h3 非 REALITY 模式必须同时提供 cert_path 和 key_path"
		}

		security := strings.ToLower(strings.TrimSpace(cfg.Security))
		validateFingerprint(fields, cfg.Fingerprint)
		// REALITY 与普通 TLS 同时开的矛盾由下面单独报；这里只在没选 REALITY 时查证书。
		plainTLS := cfg.TLS && security != "reality"
		validateStreamTLS(fields, nodeType, cfg.Network, plainTLS, acme, cfg.CertPath, cfg.KeyPath)
		validateH2NeedsTLS(fields, cfg.Network, plainTLS || (nodeType == "vless" && security == "reality"))
		if nodeType == "vmess" {
			if security == "reality" {
				fields["protocol_config.security"] = "REALITY 目前只支持 vless"
			} else if security != "" && !containsString([]string{"none", "zero", "aes-128-gcm", "chacha20-poly1305", "auto"}, security) {
				fields["protocol_config.security"] = "VMess 仅支持 none、zero、aes-128-gcm、chacha20-poly1305 或 auto"
			}
			// VMess 自带加密：裸 tcp 不算明文，放行，只在读接口给特征明显的提示
			// （Warnings，用户 2026-10-07 定）。
			if strings.TrimSpace(cfg.Flow) != "" {
				fields["protocol_config.flow"] = "VMess 没有流控，请留空"
			}
			if strings.TrimSpace(cfg.Fallback) != "" {
				fields["protocol_config.fallback"] = "VMess 没有回落，请留空"
			}
			break
		}
		validateVLESSFlow(fields, cfg.Flow, cfg.Network, security, plainTLS)
		// 回落：形状与本机/内网规则同 Trojan，也只在 tcp 承载上生效。
		validateProbeFallback(fields, cfg.Fallback)
		validateTrojanFallbackNetwork(fields, cfg.Fallback, cfg.Network)
		switch security {
		case "", "none":
			// 不加密的 VLESS（含裸 tcp）放行；裸 tcp 只在读接口与保存响应里给提示（configWarnings，用户 2026-11-30 定）
		case "reality":
			validateRealityNetwork(fields, cfg.Network)
			if nodeType != "vless" {
				fields["protocol_config.security"] = "REALITY 目前只支持 vless"
			}
			if cfg.TLS {
				// 两者都是 TLS 层，同时开等于让内核二选一，
				// 而它选哪个取决于实现细节 —— 不该让配置有这种歧义
				fields["protocol_config.tls"] = "security=reality 时 tls 必须为 false"
			}
			validateRealityFields(fields, cfg.Dest, cfg.ServerNames,
				cfg.PrivateKey, cfg.PublicKey, cfg.ShortIDs)
		default:
			fields["protocol_config.security"] = "仅支持 none 或 reality"
		}
	}
	validateCertificatePaths(fields, raw)
	return schemaVersion, fields
}

func decodeStrictProtocolObject(raw []byte, out any) error {
	if len(raw) == 0 || len(raw) > 16*1024 || len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return errors.New("protocol config must be a bounded JSON object")
	}
	if err := rejectDuplicateJSONKeys(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	return ensureJSONEOF(dec)
}

func setProtocolObjectError(fields map[string]string, err error, allowed string) {
	if errors.Is(err, errDuplicateJSONKey) {
		fields["protocol_config"] = "协议配置不能包含重复字段"
		return
	}
	fields["protocol_config"] = allowed
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func protocolJSONInt(value any) (int, bool) {
	switch value := value.(type) {
	case float64:
		return int(value), value == float64(int(value))
	case json.Number:
		parsed, err := strconv.Atoi(string(value))
		return parsed, err == nil
	case string:
		parsed, err := strconv.Atoi(strings.TrimSpace(value))
		return parsed, err == nil
	default:
		return 0, false
	}
}

func protocolJSONIntFromRaw(raw json.RawMessage) (int, bool) {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return 0, false
	}
	return protocolJSONInt(value)
}

// rejectDuplicateJSONKeys walks the token stream before unmarshalling so a
// later duplicate key cannot silently replace a value that was already
// validated. It rejects duplicates at every object nesting level.
func rejectDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if err := walkJSONValue(dec, tok); err != nil {
		return err
	}
	return ensureJSONEOF(dec)
}

func walkJSONValue(dec *json.Decoder, tok json.Token) error {
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("object key is not a string")
			}
			if _, exists := seen[key]; exists {
				return errDuplicateJSONKey
			}
			seen[key] = struct{}{}
			valueToken, err := dec.Token()
			if err != nil {
				return err
			}
			if err := walkJSONValue(dec, valueToken); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim('}') {
			return errors.New("unterminated JSON object")
		}
	case '[':
		for dec.More() {
			valueToken, err := dec.Token()
			if err != nil {
				return err
			}
			if err := walkJSONValue(dec, valueToken); err != nil {
				return err
			}
		}
		end, err := dec.Token()
		if err != nil || end != json.Delim(']') {
			return errors.New("unterminated JSON array")
		}
	default:
		return errors.New("unexpected JSON delimiter")
	}
	return nil
}

func ensureJSONEOF(dec *json.Decoder) error {
	var extra any
	err := dec.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.New("additional JSON value")
}

func containsString(items []string, value string) bool {
	for _, item := range items {
		if value == item {
			return true
		}
	}
	return false
}
