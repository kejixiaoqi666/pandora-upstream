package protocol

import (
	"slices"
	"strings"
)

// FormField 是协议表单上一个字段的显示元数据（中文名、显示条件、是否高级、默认值等）。
type FormField struct {
	Path     string `json:"path"`
	Label    string `json:"label"`
	Advanced bool   `json:"advanced,omitempty"`
	// ShowIf：每个键是另一个字段的路径，值是让本字段显示的取值（按表单字符串比较：
	// 布尔为 "true"/"false"，数字为十进制文本，"" 表示没填）；所有键同时满足才显示。
	ShowIf map[string][]string `json:"show_if,omitempty"`
	// Default 是新建时预填的值，类型同存储（number→数字、boolean→布尔、其余→字符串）；
	// 给推荐且能通过校验的值：照缺省预填后，校验只在没有缺省、必须由管理员填的字段上报错（守卫：TestSchemaFormDefaultsValidate）。
	Default     any    `json:"default,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
	// OptionLabels：枚举值 → 显示文字；键 "" 是选填枚举「不选」那一项的文字。
	OptionLabels map[string]string `json:"option_labels,omitempty"`
}

type formSpec struct {
	note   string
	fields []FormField
	hints  map[string]string
}

var utlsOptionLabels = map[string]string{"": "留空（chrome）"}

var showTLS2 = map[string][]string{"tls": {"2"}}
var showTLS1 = map[string][]string{"tls": {"1"}}
var showTLSOn = map[string][]string{"tls": {"1", "2"}}
var showTLSTrue = map[string][]string{"tls": {"true"}}

// AnyTLS 用 security 选加密层：留空 = 证书 TLS，reality = REALITY。
var showAnyTLSCert = map[string][]string{"security": {""}}
var showAnyTLSReality = map[string][]string{"security": {"reality"}}
var showNetworkTCP = map[string][]string{"network": {"tcp", ""}}
var showNetworkPath = map[string][]string{"network": {"ws", "httpupgrade", "h2", "xhttp", "xhttp-h3"}}
var showNetworkHost = map[string][]string{"network": {"ws", "httpupgrade", "h2", "xhttp", "xhttp-h3", "grpc"}}
var showNetworkGRPC = map[string][]string{"network": {"grpc"}}
var showNetworkXHTTP = map[string][]string{"network": {"xhttp", "xhttp-h3"}}
var showNetworkWS = map[string][]string{"network": {"ws"}}
var showNetworkMKCP = map[string][]string{"network": {"mkcp"}}
var showFlowVLESS = map[string][]string{"tls": {"1", "2"}, "network": {"tcp", ""}}
var showObfsPassword = map[string][]string{"obfs.type": {"salamander", "obfs2"}}

// showHy2Bandwidth：带宽上限只对 Brutal 有意义，强制 BBR 时藏起来（填了后端也会拒绝）。
var showHy2Bandwidth = map[string][]string{"ignore_client_bandwidth": {"", "false"}}
var showMaskAES = map[string][]string{"network": {"mkcp"}, "mask": {"mkcp-aes128gcm"}}
var showCertModeFile = map[string][]string{"cert_mode": {"file"}}
var showCertModeACME = map[string][]string{"cert_mode": {"acme"}}
var showCertChallengeDNS = map[string][]string{"cert_challenge": {CertChallengeDNS}}

// mergeShowIf 合并两组显示条件（各键同时满足），拷贝出新 map，不改共享的 show* 变量。
func mergeShowIf(base map[string][]string, extra map[string][]string) map[string][]string {
	if base == nil && len(extra) == 0 {
		return nil
	}
	out := make(map[string][]string)
	for k, v := range base {
		out[k] = append([]string(nil), v...)
	}
	for k, v := range extra {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func cloneFields(in []FormField) []FormField {
	return append([]FormField(nil), in...)
}

func realityFields() []FormField { return realityFieldsIf(showTLS2) }

// realityFieldsIf 是 REALITY 的五项参数，showIf 是让它们显示的条件（vless / trojan 看 tls=2，AnyTLS 看 security=reality）。
func realityFieldsIf(showIf map[string][]string) []FormField {
	return []FormField{
		{Path: "reality_settings.dest", Label: "REALITY 目标站（dest）", ShowIf: showIf, Default: "www.apple.com:443", Placeholder: "www.apple.com:443"},
		{Path: "reality_settings.server_name", Label: "REALITY SNI", ShowIf: showIf, Default: "www.apple.com", Placeholder: "www.apple.com"},
		{Path: "reality_settings.private_key", Label: "REALITY 私钥", ShowIf: showIf},
		{Path: "reality_settings.public_key", Label: "REALITY 公钥", ShowIf: showIf},
		{Path: "reality_settings.short_id", Label: "REALITY short_id", ShowIf: showIf, Placeholder: "0a1b2c3d"},
	}
}

func transportFields() []FormField {
	return []FormField{
		{Path: "network_settings.path", Label: "路径（path）", ShowIf: showNetworkPath, Placeholder: "/ws"},
		{Path: "network_settings.headers.Host", Label: "Host 头", ShowIf: showNetworkHost, Placeholder: "cdn.example.com"},
		{Path: "network_settings.serviceName", Label: "gRPC serviceName", ShowIf: showNetworkGRPC, Placeholder: "grpc"},
		{Path: "network_settings.mode", Label: "XHTTP 模式", ShowIf: showNetworkXHTTP},
		{Path: "ws_path", Label: "ws_path（兼容字段）", Advanced: true, ShowIf: showNetworkWS},
		{Path: "grpc_path", Label: "grpc_path（兼容字段）", Advanced: true, ShowIf: showNetworkGRPC},
	}
}

func xhttpFields() []FormField {
	return []FormField{
		{Path: "headers", Label: "自定义响应头", Advanced: true, ShowIf: showNetworkXHTTP, Placeholder: `{"X-Foo":"bar"}`},
		{Path: "sc_max_each_post_bytes", Label: "每次上行最大字节", Advanced: true, ShowIf: showNetworkXHTTP, Placeholder: `1000000 或 "500000-1000000"`},
		{Path: "sc_min_posts_interval_ms", Label: "上行最小间隔（毫秒）", Advanced: true, ShowIf: showNetworkXHTTP},
		{Path: "sc_max_buffered_posts", Label: "最多缓存的上行包", Advanced: true, ShowIf: showNetworkXHTTP},
		{Path: "sc_stream_up_server_secs", Label: "stream-up 保活秒数", Advanced: true, ShowIf: showNetworkXHTTP, Placeholder: `"20-80"`},
		{Path: "session_placement", Label: "session 位置", Advanced: true, ShowIf: showNetworkXHTTP},
		{Path: "session_key", Label: "session 键名", Advanced: true, ShowIf: showNetworkXHTTP},
		{Path: "seq_placement", Label: "seq 位置", Advanced: true, ShowIf: showNetworkXHTTP},
		{Path: "seq_key", Label: "seq 键名", Advanced: true, ShowIf: showNetworkXHTTP},
		{Path: "uplink_http_method", Label: "上行 HTTP 方法", Advanced: true, ShowIf: showNetworkXHTTP},
		{Path: "uplink_data_placement", Label: "上行数据位置", Advanced: true, ShowIf: showNetworkXHTTP},
		{Path: "uplink_data_key", Label: "上行数据键名", Advanced: true, ShowIf: showNetworkXHTTP},
		{Path: "uplink_chunk_size", Label: "上行分块大小", Advanced: true, ShowIf: showNetworkXHTTP},
		{Path: "server_max_header_bytes", Label: "服务端最大头部字节", Advanced: true, ShowIf: showNetworkXHTTP},
	}
}

func mkcpFields() []FormField {
	return []FormField{
		{Path: "mask", Label: "mKCP 掩码", ShowIf: showNetworkMKCP, Placeholder: "none 或 mkcp-aes128gcm"},
		{Path: "mask_password", Label: "掩码密码", ShowIf: showMaskAES},
		{Path: "mtu", Label: "MTU", Advanced: true, ShowIf: showNetworkMKCP},
		{Path: "tti", Label: "TTI（毫秒）", Advanced: true, ShowIf: showNetworkMKCP},
		{Path: "uplink_capacity", Label: "上行容量（MB/s）", Advanced: true, ShowIf: showNetworkMKCP, Placeholder: "留空按 5"},
		{Path: "downlink_capacity", Label: "下行容量（MB/s）", Advanced: true, ShowIf: showNetworkMKCP, Placeholder: "留空按 20"},
		{Path: "congestion", Label: "拥塞控制", Advanced: true, ShowIf: showNetworkMKCP},
		{Path: "read_buffer_size", Label: "读缓冲（MB）", Advanced: true, ShowIf: showNetworkMKCP},
		{Path: "write_buffer_size", Label: "写缓冲（MB）", Advanced: true, ShowIf: showNetworkMKCP},
	}
}

func certModeFields(showIf map[string][]string) []FormField {
	certPh := nodeCertificateDir + "example.com/fullchain.pem"
	keyPh := nodeCertificateDir + "example.com/privkey.pem"
	fileIf := mergeShowIf(showIf, showCertModeFile)
	acmeIf := mergeShowIf(showIf, showCertModeACME)
	dnsIf := mergeShowIf(acmeIf, showCertChallengeDNS)
	out := []FormField{
		{Path: "cert_mode", Label: "证书来源", Default: "self", OptionLabels: map[string]string{"self": "自签（自动，客户端按指纹校验）", "acme": "自动申请（Let's Encrypt）", "file": "手填证书路径"}},
		{Path: "cert_challenge", Label: "验证方式", Default: CertChallengeHTTP, ShowIf: acmeIf, OptionLabels: map[string]string{
			"": "默认（HTTP-01）", CertChallengeHTTP: "HTTP-01（要 80 端口）", CertChallengeDNS: "DNS-01（托管商 API，免 80 端口）"}},
		{Path: "dns_provider", Label: "DNS 托管商", ShowIf: dnsIf, OptionLabels: dnsProviderLabels()},
		{Path: "dns_env", Label: "托管商凭据", ShowIf: dnsIf, Placeholder: `{"CLOUDFLARE_DNS_API_TOKEN":"..."}`},
		{Path: "cert_path", Label: "证书路径", Placeholder: certPh, ShowIf: fileIf},
		{Path: "key_path", Label: "私钥路径", Placeholder: keyPh, ShowIf: fileIf},
	}
	if showIf != nil {
		out[0].ShowIf = showIf
	}
	return out
}

// dnsProviderLabels 是 DNS 托管商下拉的显示文字：中文名加正名；不在表里的退回正名。
func dnsProviderLabels() map[string]string {
	labels := map[string]string{
		"alidns": "阿里云 DNS", "tencentcloud": "腾讯云 DNSPod", "cloudflare": "Cloudflare", "godaddy": "GoDaddy",
		"namecheap": "Namecheap", "namesilo": "NameSilo", "digitalocean": "DigitalOcean", "hetzner": "Hetzner",
		"gandi": "Gandi", "porkbun": "Porkbun", "netlify": "Netlify", "vultr": "Vultr", "desec": "deSEC",
		"duckdns": "DuckDNS", "bunny": "Bunny", "ovh": "OVH",
	}
	out := make(map[string]string, len(DNSProviders)+1)
	out[""] = "请选择托管商"
	for _, name := range DNSProviderNames() {
		if label, ok := labels[name]; ok {
			out[name] = label
		} else {
			out[name] = name
		}
	}
	return out
}

func clientTLSFieldsForCertMode(showIf map[string][]string) []FormField {
	insecureIf := mergeShowIf(showIf, showCertModeFile)
	out := []FormField{
		{Path: "tls_settings.server_name", Label: "客户端 SNI", Placeholder: "example.com"},
		{Path: "tls_settings.allow_insecure", Label: "允许不安全证书", ShowIf: insecureIf},
	}
	if showIf != nil {
		out[0].ShowIf = showIf
	}
	return out
}

func appendAll(dst []FormField, parts ...[]FormField) []FormField {
	for _, p := range parts {
		dst = append(dst, p...)
	}
	return dst
}

var protocolForms = map[string]formSpec{
	"vless": {
		note: "缺省是 REALITY + tcp + xtls-rprx-vision：目标站与 SNI 已预填常用值（不懂就保持不动），密钥对进到这一步会自动生成；也可选普通 TLS（1），证书可自动申请或手填；不加密时裸 tcp 能保存，但 UUID 和目标地址都是明文，只适合 IEPL 专线、国内段这类可信线路；走公网要换 ws / httpupgrade / grpc / xhttp 并套 CDN。",
		fields: appendAll(nil,
			[]FormField{
				{Path: "network", Label: "传输方式", Default: "tcp"},
				{Path: "tls", Label: "加密", Default: 2, OptionLabels: map[string]string{"0": "0 · 不加密", "1": "1 · TLS", "2": "2 · REALITY"}},
				{Path: "flow", Label: "流控（flow）", Default: "xtls-rprx-vision", ShowIf: showFlowVLESS, OptionLabels: map[string]string{"": "留空"}},
				{Path: "utls", Label: "uTLS 指纹", ShowIf: showTLSOn, OptionLabels: utlsOptionLabels},
			},
			realityFields(), transportFields(),
			[]FormField{{Path: "fallback", Label: "回落地址", ShowIf: showNetworkTCP, Placeholder: "127.0.0.1:80"}},
			certModeFields(showTLS1), clientTLSFieldsForCertMode(showTLS1), mkcpFields(), xhttpFields(),
		),
		hints: map[string]string{
			"tls":                         "缺省 2 · REALITY。选 1 · TLS 要证书（自动申请或手填）且传输不能是 xhttp；选 0 · 不加密时裸 tcp 能保存但是明文，只适合可信线路，走公网要换 ws / grpc 等传输套 CDN。",
			"ws_path":                     "旧字段名，与「路径」二选一即可。",
			"grpc_path":                   "旧字段名，与 serviceName 二选一即可。",
			"mask":                        "把 UDP 包变成随机字节，盖掉 mKCP 自身的特征。",
			"tls_settings.server_name":    "只进订阅，告诉客户端握手用的域名。",
			"tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
		},
	},
	"vmess": {
		note: "VMess 自带加密，不开 TLS 也能用：建议用 ws / httpupgrade / grpc / xhttp 并套 CDN 或 TLS 反代；裸 tcp 能保存，但特征明显、容易被识别封锁。要节点自己带 TLS，加密选 1 · TLS，证书可自动申请或手填。",
		fields: appendAll(nil,
			[]FormField{
				{Path: "network", Label: "传输方式"},
				{Path: "tls", Label: "加密", Default: 0, OptionLabels: map[string]string{"0": "0 · 不加密", "1": "1 · TLS"}},
				{Path: "security", Label: "加密方式", OptionLabels: map[string]string{"": "默认"}},
				{Path: "utls", Label: "uTLS 指纹", Advanced: true, ShowIf: showTLS1, OptionLabels: utlsOptionLabels},
			},
			transportFields(), certModeFields(showTLS1), clientTLSFieldsForCertMode(showTLS1), mkcpFields(), xhttpFields(),
		),
		hints: map[string]string{
			"tls":                         "VMess 不支持 REALITY，只有 0 · 不加密 与 1 · TLS 两项；选 1 · TLS 要证书（自动申请或手填）。",
			"ws_path":                     "旧字段名，与「路径」二选一即可。",
			"grpc_path":                   "旧字段名，与 serviceName 二选一即可。",
			"mask":                        "把 UDP 包变成随机字节，盖掉 mKCP 自身的特征。",
			"tls_settings.server_name":    "只进订阅，告诉客户端握手用的域名。",
			"tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
		},
	},
	"trojan": {
		note: "缺省是普通 TLS（1）+ 自动申请证书（Let's Encrypt）：上线前把对外地址解析到这台服务器；也可选 REALITY（2）。Trojan 不能不加密；没有流控。",
		fields: appendAll(nil,
			[]FormField{
				{Path: "network", Label: "传输方式", Default: "tcp"},
				{Path: "tls", Label: "加密", Default: 1, OptionLabels: map[string]string{"1": "1 · TLS", "2": "2 · REALITY"}},
				{Path: "utls", Label: "uTLS 指纹", OptionLabels: utlsOptionLabels},
			},
			certModeFields(showTLS1), clientTLSFieldsForCertMode(showTLS1), realityFields(), transportFields(),
			[]FormField{{Path: "fallback", Label: "回落地址", ShowIf: showNetworkTCP, Placeholder: "127.0.0.1:80"}},
			mkcpFields(),
		),
		hints: map[string]string{
			"ws_path":                     "旧字段名，与「路径」二选一即可。",
			"grpc_path":                   "旧字段名，与 serviceName 二选一即可。",
			"mask":                        "把 UDP 包变成随机字节，盖掉 mKCP 自身的特征。",
			"tls_settings.server_name":    "只进订阅，告诉客户端握手用的域名。",
			"tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
		},
	},
	"shadowsocks": {
		note:   "只有加密方式一项；用户密钥由面板按订阅生成。",
		fields: []FormField{{Path: "cipher", Label: "加密方式", Default: "aes-256-gcm"}},
	},
	"hysteria2": {
		note: "走 UDP；证书默认自动申请（HTTP-01 要 80 端口，也可改用 DNS-01），也可以手填路径。",
		fields: appendAll(nil,
			[]FormField{{Path: "network", Label: "传输方式", Default: "udp"}},
			certModeFields(nil),
			[]FormField{
				{Path: "obfs.type", Label: "混淆类型", OptionLabels: map[string]string{"": "不混淆", "obfs2": "obfs2（HY3，仅专属客户端）"}},
				{Path: "obfs.password", Label: "混淆密码", ShowIf: showObfsPassword},
				{Path: "ignore_client_bandwidth", Label: "强制 BBR（忽略客户端带宽）", Default: false},
				{Path: "bandwidth.up", Label: "上行带宽（Mbps）", Placeholder: "留空不限", ShowIf: showHy2Bandwidth},
				{Path: "bandwidth.down", Label: "下行带宽（Mbps）", Placeholder: "留空不限", ShowIf: showHy2Bandwidth},
				{Path: "hop_ports", Label: "端口跳跃范围", Advanced: true, Placeholder: "例如 20000-20050；最多 64 个，留空不跳跃"},
				{Path: "hop_interval", Label: "跳跃时间间隔", Advanced: true, Placeholder: "例如 30s；留空按默认 30s"},
				{Path: "bandwidth_cap_mbps", Label: "客户端带宽上限（Mbps）", Placeholder: "留空按节点带宽", ShowIf: showHy2Bandwidth},
				{Path: "adaptive_brutal", Label: "自适应 Brutal（按丢包调速率）", Default: false, ShowIf: showHy2Bandwidth},
				{Path: "hy3_caps", Label: "HY3 能力协商", Advanced: true, Placeholder: "留空不协商；如 adaptive-cc,portpool"},
				{Path: "udp_timeout", Label: "UDP 超时", Advanced: true, Placeholder: "留空按 5m"},
			},
			clientTLSFieldsForCertMode(nil),
		),
		hints: map[string]string{
			"tls_settings.server_name":    "只进订阅，告诉客户端握手用的域名。",
			"tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
			"bandwidth_cap_mbps":          "每个用户的带宽总上限（Mbps）：客户端填得再高也按这个值发，同一用户开多条连接时按连接数平分，防止虚报挤占节点。留空按节点上行带宽。",
			"adaptive_brutal":             "按实测延迟自动调 Brutal 速率：队列堆积（延迟远高于基准）时降速、稳定后逐步加回。客户端把带宽填高于线路实际时更稳；与强制 BBR 互斥。",
			"hy3_caps":                    "HY3 能力（逗号分隔，只对我们的专属客户端生效，第三方客户端照常按 HY2 连）：fec 给 UDP 加纠错、丢包时当场恢复；mp 多条线路合成一个会话，切网络不断；portpool 给每个用户下发自己的一组跳跃端口（要先填端口跳跃范围）；tcp-fallback 同端口再听 TCP，UDP 被封时走 TCP；adaptive-cc 自适应 Brutal。obfs2 在「混淆类型」里选。留空保持纯 HY2。",
		},
	},
	"tuic": {
		note: "走 UDP；证书默认自动申请（HTTP-01 要 80 端口，也可改用 DNS-01），也可以手填路径。",
		fields: appendAll(nil,
			[]FormField{{Path: "network", Label: "传输方式", Default: "udp"}},
			certModeFields(nil),
			[]FormField{
				{Path: "congestion_control", Label: "拥塞控制", OptionLabels: map[string]string{"": "留空（cubic）"}},
				{Path: "zero_rtt", Label: "0-RTT"},
				{Path: "auth_timeout", Label: "认证超时", Advanced: true, Placeholder: "留空按 3s"},
				{Path: "heartbeat", Label: "心跳间隔", Advanced: true, Placeholder: "留空按 10s"},
				{Path: "udp_timeout", Label: "UDP 超时", Advanced: true, Placeholder: "留空按 5m"},
			},
			clientTLSFieldsForCertMode(nil),
		),
		hints: map[string]string{
			"tls_settings.server_name":    "只进订阅，告诉客户端握手用的域名。",
			"tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
		},
	},
	"juicity": {
		note: "走 UDP；证书默认自动申请（HTTP-01 要 80 端口，也可改用 DNS-01），也可以手填路径。",
		fields: appendAll(nil,
			[]FormField{{Path: "network", Label: "传输方式", Default: "udp"}},
			certModeFields(nil),
			[]FormField{{Path: "congestion_control", Label: "拥塞控制", OptionLabels: map[string]string{"": "默认"}}},
		),
	},
	"anytls": {
		note: "缺省是证书 TLS，证书必填（默认自动申请）：没证书时节点会以明文起，而客户端都强制 TLS，存得进去却谁都连不上。也可选 REALITY：借用真实站点的握手、不要证书，但客户端要 sing-box 内核。",
		fields: appendAll(nil,
			[]FormField{
				{Path: "network", Label: "传输方式", Default: "tcp"},
				{Path: "security", Label: "加密层", OptionLabels: map[string]string{"": "证书 TLS", "reality": "REALITY（免证书）"}},
				{Path: "tls", Label: "开启 TLS", ShowIf: showAnyTLSCert},
			},
			certModeFields(showAnyTLSCert),
			[]FormField{
				{Path: "padding_scheme", Label: "填充方案", Advanced: true, Placeholder: `["stop=8","0=30-30"]`},
				{Path: "utls", Label: "uTLS 指纹", OptionLabels: utlsOptionLabels},
			},
			clientTLSFieldsForCertMode(showAnyTLSCert),
			realityFieldsIf(showAnyTLSReality),
			[]FormField{{Path: "fallback", Label: "回落地址", Placeholder: "127.0.0.1:80"}},
		),
		hints: map[string]string{
			"tls_settings.server_name":    "只进订阅，告诉客户端握手用的域名。",
			"tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
		},
	},
	"naive": {
		note: "必须开 TLS；证书默认自动申请，也可以手填路径。",
		fields: appendAll(nil,
			[]FormField{
				{Path: "network", Label: "传输方式", Default: "tcp"},
				{Path: "tls", Label: "开启 TLS", Default: true},
			},
			certModeFields(nil),
			[]FormField{{Path: "security", Label: "security", Advanced: true, Default: "none"}},
			clientTLSFieldsForCertMode(nil),
			[]FormField{{Path: "fallback", Label: "回落地址", Placeholder: "127.0.0.1:80"}},
		),
		hints: map[string]string{
			"tls_settings.server_name":    "只进订阅，告诉客户端握手用的域名。",
			"tls_settings.allow_insecure": "只进订阅；手填自签证书时才打开，自动申请的证书不需要。",
		},
	},
	"shadowtls": {
		note: "借用一个真实站点的 TLS 握手，外面再套一层 Shadowsocks。",
		fields: []FormField{
			{Path: "network", Label: "传输方式", Default: "tcp"},
			{Path: "version", Label: "版本", Default: 3},
			{Path: "password", Label: "密码"},
			{Path: "handshake_server", Label: "握手站点", Placeholder: "www.apple.com"},
			{Path: "server_port", Label: "握手端口", Placeholder: "443"},
			{Path: "server", Label: "内层服务地址", Advanced: true},
			{Path: "method", Label: "内层加密方式", Default: "aes-256-gcm"},
			{Path: "strict", Label: "严格模式", Default: false},
			{Path: "wildcard_sni", Label: "通配 SNI", Default: "off"},
		},
		hints: map[string]string{
			"handshake_server": "被借用握手的真实站点。",
			"wildcard_sni":     "打开后服务端用客户端给的 SNI 当握手目标，等于认证用户能让节点去连任意主机的 443；默认 off。",
		},
	},
	"mieru": {
		note:   "只有传输方式一项。",
		fields: []FormField{{Path: "transport", Label: "传输方式", Default: "TCP"}},
	},
	"socks": {
		note: "开 TLS 时需要证书：默认自动申请，也可以手填路径。",
		fields: appendAll(nil,
			[]FormField{
				{Path: "network", Label: "传输方式"},
				{Path: "tls", Label: "开启 TLS", Default: false},
			},
			certModeFields(showTLSTrue),
			[]FormField{{Path: "security", Label: "security", Advanced: true, Default: "none"}},
		),
	},
	"http": {
		note: "开 TLS 时需要证书：默认自动申请，也可以手填路径。",
		fields: appendAll(nil,
			[]FormField{
				{Path: "network", Label: "传输方式", Default: "tcp"},
				{Path: "tls", Label: "开启 TLS", Default: false},
			},
			certModeFields(showTLSTrue),
			[]FormField{{Path: "security", Label: "security", Advanced: true, Default: "none"}},
		),
	},
}

// withForms 给每个 schema 挂上表单元数据；表单表里的额外说明只补进 Hints 里还没有的键。
func withForms(in []Schema) []Schema {
	out := make([]Schema, len(in))
	for i, s := range in {
		out[i] = s
		spec, ok := protocolForms[s.NodeType]
		if !ok {
			spec, ok = newProtocolForms[s.NodeType]
		}
		if !ok {
			continue
		}
		out[i].Note = spec.note
		out[i].Fields = pruneShowIf(s, appendAll(cloneFields(spec.fields), clientParamFields(s.NodeType), bandwidthLimitFields(), listenIPFields()))
		hints := cloneStringMap(out[i].Hints)
		for k, v := range spec.hints {
			if _, exists := hints[k]; !exists {
				hints[k] = v
			}
		}
		out[i].Hints = withFieldHints(s.NodeType, out[i].Fields, hints)
	}
	return out
}

// pruneShowIf 把共用的显示条件收窄到本协议的枚举：取值不在本协议枚举里的去掉（如 trojan 没有 xhttp）。
// 某个键一个可选值都不剩时留空列表，前端据此永不显示该字段（如 vless / vmess 暂不开放普通 TLS 的证书路径）；
// 字段本身仍保留，满足「每个 AllowedProperties 恰好出现一次」。
func pruneShowIf(s Schema, fields []FormField) []FormField {
	for i := range fields {
		if len(fields[i].ShowIf) == 0 {
			continue
		}
		next := make(map[string][]string, len(fields[i].ShowIf))
		for dep, vals := range fields[i].ShowIf {
			enums := schemaEnums(s, dep)
			kept := make([]string, 0, len(vals))
			for _, v := range vals {
				if v == "" || enums == nil || slices.Contains(enums, v) {
					kept = append(kept, v)
				}
			}
			next[dep] = kept
		}
		fields[i].ShowIf = next
	}
	return fields
}

// schemaEnums 是字段的枚举：先按完整路径，再按末段键名，cipher / method 取 Methods；没有枚举回 nil。
func schemaEnums(s Schema, path string) []string {
	if e, ok := s.Enums[path]; ok {
		return e
	}
	leaf := path
	if i := strings.LastIndex(path, "."); i >= 0 {
		leaf = path[i+1:]
	}
	if e, ok := s.Enums[leaf]; ok {
		return e
	}
	if path == "cipher" || path == "method" {
		return s.Methods
	}
	return nil
}
