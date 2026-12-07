package protocol

// 2026-11-15 转正的三协议 hy3、fless、fraw（合同见 docs/protocols/integration.md）：schema、表单、
// 翻译与严格校验都在这一个文件；节点端能不能跑由 node service 的 proto_*_v1 能力门判定。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/netip"
	"slices"
	"strings"
)

// flessCarriers 是 Fless 的承载外壳，与 pdnd kernel/fless.go 同组。
var flessCarriers = []string{"ftps", "webdav", "direct"}

// flessMaxListeners 是非对称附加入口的上限，与 pdnd kernel/fless_listeners.go 同值。
const flessMaxListeners = 3

// frawMaxCandidates 是 Fraw 远端候选 IP 的上限，与 pdnd outbound/fraw.go 同值。
const frawMaxCandidates = 16

// statusExperimental 标在自研的三个协议（hy3、fless、fraw）上：线格式与认证还没过独立审查。
// 面板照常保存、校验、下发这类节点；后台新建节点的协议列表缺省只列 stable（前端 nodes/protocol-form.ts 的 isSelectable），所以缺省不显示。
const statusExperimental = "experimental"

// newProtocolSchemas 由 hysteria2 的 schema 派生 hy3，另加 fless、fraw。
func newProtocolSchemas(hysteria2 Schema) []Schema {
	hy3 := hysteria2
	hy3.NodeType = "hy3"
	hy3.Status = statusExperimental
	hy3.Required = slices.Clone(hysteria2.Required)
	hy3.AllowedProperties = append(slices.Clone(hysteria2.AllowedProperties), "hy3_mode")
	hy3.Enums = map[string][]string{}
	for k, v := range hysteria2.Enums {
		hy3.Enums[k] = slices.Clone(v)
	}
	hy3.Enums["hy3_mode"] = []string{"turbo", "masque", "auto"}
	hy3.PropertyTypes = cloneStringMap(hysteria2.PropertyTypes)
	hy3.SensitiveProperties = slices.Clone(hysteria2.SensitiveProperties)
	hy3.Hints = cloneStringMap(hysteria2.Hints)
	hy3.Hints["hy3_mode"] = "turbo：HY3 能力协商（缺省，我们的客户端用这个）；masque：只接标准 RFC 9298 CONNECT-UDP，可过 CDN 与企业 HTTP/3 网关，我们的客户端暂不支持，订阅不出；auto：两种都接。masque 与 auto 不能配混淆。"

	return []Schema{hy3,
		{NodeType: "fless", Version: 1, Status: statusExperimental,
			Required: []string{"reality_settings.dest", "reality_settings.server_name", "reality_settings.private_key",
				"reality_settings.public_key", "reality_settings.short_id", "carrier"},
			AllowedProperties: []string{"network", "reality_settings.dest", "reality_settings.server_name",
				"reality_settings.private_key", "reality_settings.public_key", "reality_settings.short_id",
				"carrier", "topology", "additional_listeners"},
			Enums: map[string][]string{"network": {"tcp"}, "carrier": slices.Clone(flessCarriers),
				"topology": {"standard", "asymmetric"}},
			PropertyTypes:       withRealityListTypes(map[string]string{"additional_listeners": "json"}),
			SensitiveProperties: []string{"private_key"},
			Hints: withRealityHints(map[string]string{
				"network":              "Fless 固定走 TCP，端口必须是 443。",
				"carrier":              "REALITY 里面的业务外壳：ftps 模拟 FTPS 文件传输，webdav 模拟网盘，direct 不加外壳、最快。",
				"topology":             "standard：上下行同一个地址；asymmetric：上行连本节点主地址，下行连下面填的附加入口（本机另一个公网 IP 的 443），抓包时两条连接对不上号。",
				"additional_listeners": `只在上下行分离时填：1 到 3 个本机独立公网 IP，例如 [{"listen":"203.0.113.9","carrier":"webdav"}]；REALITY 参数沿用上面这组，下行用第一个。`,
			})},
		{NodeType: "fraw", Version: 1, Status: statusExperimental,
			Required:          []string{"cert_mode", "cert_path", "key_path", "candidate_ips"},
			AllowedProperties: []string{"network", "mode", "cert_mode", "cert_path", "key_path", "candidate_ips", "tls_settings.server_name"},
			Enums:             map[string][]string{"network": {"tcp"}, "mode": {"datachannel", "media"}, "cert_mode": {"self", "acme", "file"}},
			PropertyTypes:     map[string]string{"candidate_ips": "list"},
			Hints: withCertModeHints(map[string]string{
				"network":       "端口是 HTTPS 信令（TCP）；数据走 WebRTC，UDP 端口由系统分配，不占这个端口。",
				"mode":          "datachannel：用 WebRTC 数据通道代理 TCP/UDP；media：同样代理 TCP/UDP，但外面看是一路 VP8 视频通话（SRTP 加密的视频包），不是可播放的视频。media 要求服务器上所有在线机器的节点端都支持，客户端也要支持才连得上。",
				"candidate_ips": "这台机器网卡上的公网 IP（可填多个，逗号分隔），客户端只连这些地址；不能填通配、回环、组播或链路本地地址。机器在 1:1 NAT 后面（网卡上没有公网 IP）暂不支持。",
			}),
		},
	}
}

var newProtocolForms = map[string]formSpec{
	"hy3": {
		note: "HY3 是我们自己的 QUIC 协议（hysteria2 的超集），只下发给声明支持它的专属客户端；服务器上所有在线机器的节点端都要支持才能上线。",
		fields: appendAll(nil,
			[]FormField{
				{Path: "network", Label: "传输方式", Default: "udp"},
				{Path: "hy3_mode", Label: "工作模式", Default: "turbo", OptionLabels: map[string]string{"turbo": "turbo · 能力协商", "masque": "masque · 标准 CONNECT-UDP", "auto": "auto · 两种都接"}},
			},
			protocolForms["hysteria2"].fields[1:],
		),
		hints: protocolForms["hysteria2"].hints,
	},
	"fless": {
		note: "Fless 走 TCP 443 + REALITY，借用大厂站点握手、不用域名和证书；只下发给声明支持它的专属客户端。",
		fields: appendAll(nil,
			[]FormField{{Path: "network", Label: "传输方式", Default: "tcp"}},
			realityFieldsIf(nil),
			[]FormField{
				{Path: "carrier", Label: "业务外壳", Default: "webdav", OptionLabels: map[string]string{"ftps": "ftps · FTPS 文件传输", "webdav": "webdav · 网盘", "direct": "direct · 不加外壳"}},
				{Path: "topology", Label: "上下行", Default: "standard", OptionLabels: map[string]string{"standard": "同一地址", "asymmetric": "上下行分离（附加入口）"}},
				{Path: "additional_listeners", Label: "附加入口", ShowIf: map[string][]string{"topology": {"asymmetric"}}, Placeholder: `[{"listen":"203.0.113.9","carrier":"webdav"}]`},
			},
		),
	},
	"fraw": {
		note: "Fraw 用 WebRTC 代理流量（数据通道或视频通话外形），信令走 HTTPS；只下发给声明支持它的专属客户端。",
		fields: appendAll(nil,
			[]FormField{
				{Path: "network", Label: "传输方式", Default: "tcp"},
				{Path: "mode", Label: "工作模式", Default: "datachannel", OptionLabels: map[string]string{"datachannel": "DataChannel · TCP/UDP 代理", "media": "media · 视频通话外形"}},
			},
			certModeFields(nil),
			[]FormField{
				{Path: "candidate_ips", Label: "公网候选 IP", Placeholder: "203.0.113.10"},
				{Path: "tls_settings.server_name", Label: "客户端 SNI", Advanced: true, Placeholder: "example.com"},
			},
		),
	},
}

// flessListenerForm 是表单里附加入口一项允许的键；其余 REALITY 参数由翻译层从主入口补齐。
var flessListenerForm = []string{"listen", "carrier"}

// expandFlessListeners 把表单的附加入口（只有 listen、carrier）补成节点端要的完整 REALITY 入口。
func expandFlessListeners(cfg map[string]any) {
	items, ok := cfg["additional_listeners"].([]any)
	if !ok {
		return
	}
	out := make([]any, 0, len(items))
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			out = append(out, item)
			continue
		}
		full := make(map[string]any, len(entry)+4)
		for k, v := range entry {
			full[k] = v
		}
		for _, k := range []string{"dest", "server_names", "private_key", "short_ids"} {
			if _, has := full[k]; !has {
				if v, ok := cfg[k]; ok {
					full[k] = v
				}
			}
		}
		out = append(out, full)
	}
	cfg["additional_listeners"] = out
}

// flessFormProblems 查表单形状里附加入口每一项只带 listen、carrier（在翻译补齐之前查）。
func flessFormProblems(stored map[string]any, fields map[string]string) {
	raw, exists := stored["additional_listeners"]
	if !exists {
		return
	}
	items, ok := raw.([]any)
	if !ok {
		fields["protocol_config.additional_listeners"] = "附加入口必须是数组"
		return
	}
	for _, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			fields["protocol_config.additional_listeners"] = "附加入口每一项必须是对象"
			return
		}
		for k := range entry {
			if !slices.Contains(flessListenerForm, k) {
				fields["protocol_config.additional_listeners"] = "附加入口每一项只能填 listen 与 carrier，REALITY 参数沿用主入口"
				return
			}
		}
	}
}

// validateFlessKernel 是 fless 的严格校验（翻译后的内核形状）。
func validateFlessKernel(fields map[string]string, port int, raw json.RawMessage) {
	type listener struct {
		Listen      string   `json:"listen"`
		Carrier     string   `json:"carrier"`
		Dest        string   `json:"dest"`
		ServerNames []string `json:"server_names"`
		PrivateKey  string   `json:"private_key"`
		ShortIDs    []string `json:"short_ids"`
	}
	var cfg struct {
		Network             string          `json:"network"`
		Security            string          `json:"security"`
		WireVersion         json.RawMessage `json:"wire_version"`
		Carrier             string          `json:"carrier"`
		Topology            string          `json:"topology"`
		Dest                string          `json:"dest"`
		ServerNames         []string        `json:"server_names"`
		PrivateKey          string          `json:"private_key"`
		PublicKey           string          `json:"public_key"`
		ShortIDs            []string        `json:"short_ids"`
		AdditionalListeners []listener      `json:"additional_listeners"`
	}
	if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
		setProtocolObjectError(fields, err, "Fless 配置包含不支持的字段或类型")
		return
	}
	if port != 443 {
		fields["server_port"] = "Fless 只能用 443 端口"
	}
	if network := strings.ToLower(strings.TrimSpace(cfg.Network)); network != "" && network != "tcp" {
		fields["protocol_config.network"] = "Fless 仅支持 TCP"
	}
	if !slices.Contains(flessCarriers, cfg.Carrier) {
		fields["protocol_config.carrier"] = "业务外壳只能是 ftps、webdav 或 direct"
	}
	validateRealityFields(fields, cfg.Dest, cfg.ServerNames, cfg.PrivateKey, cfg.PublicKey, cfg.ShortIDs)
	switch cfg.Topology {
	case "", "standard":
		if len(cfg.AdditionalListeners) > 0 {
			fields["protocol_config.additional_listeners"] = "上下行同一地址时不填附加入口"
		}
		return
	case "asymmetric":
	default:
		fields["protocol_config.topology"] = "上下行只能是 standard 或 asymmetric"
		return
	}
	if n := len(cfg.AdditionalListeners); n == 0 || n > flessMaxListeners {
		fields["protocol_config.additional_listeners"] = "上下行分离时要填 1 到 3 个附加入口"
		return
	}
	seen := map[netip.Addr]bool{}
	for _, l := range cfg.AdditionalListeners {
		addr, err := netip.ParseAddr(strings.TrimSpace(l.Listen))
		addr = addr.Unmap()
		if err != nil || addr.Zone() != "" || !publicCandidate(addr) {
			fields["protocol_config.additional_listeners"] = "附加入口的 listen 必须是本机的公网 IP（不能是通配、回环、内网、组播或链路本地地址）"
			return
		}
		if seen[addr] {
			fields["protocol_config.additional_listeners"] = "附加入口的 IP 不能重复"
			return
		}
		seen[addr] = true
		if !slices.Contains(flessCarriers, l.Carrier) {
			fields["protocol_config.additional_listeners"] = "附加入口的业务外壳只能是 ftps、webdav 或 direct"
			return
		}
	}
}

// validateFrawKernel 是 fraw 的严格校验（翻译后的内核形状，客户端 SNI 已由 takeClientTLSHints 取走）。
func validateFrawKernel(fields map[string]string, raw json.RawMessage) {
	var cfg struct {
		Network      string          `json:"network"`
		Mode         string          `json:"mode"`
		WireVersion  json.RawMessage `json:"wire_version"`
		TLS          bool            `json:"tls"`
		CertMode     string          `json:"cert_mode"`
		CertPath     string          `json:"cert_path"`
		KeyPath      string          `json:"key_path"`
		CandidateIPs []string        `json:"candidate_ips"`
	}
	if err := decodeStrictProtocolObject(raw, &cfg); err != nil {
		setProtocolObjectError(fields, err, "Fraw 配置包含不支持的字段或类型")
		return
	}
	if network := strings.ToLower(strings.TrimSpace(cfg.Network)); network != "" && network != "tcp" {
		fields["protocol_config.network"] = "Fraw 的信令端口只走 TCP"
	}
	if cfg.Mode != "datachannel" && cfg.Mode != "media" {
		fields["protocol_config.mode"] = "工作模式只能是 datachannel 或 media"
	}
	acme := certModeOf(fields, cfg.CertMode, cfg.CertPath, cfg.KeyPath)
	if !acme && strings.TrimSpace(cfg.CertPath) == "" {
		fields["protocol_config.cert_path"] = "Fraw 必须提供 cert_path"
	}
	if !acme && strings.TrimSpace(cfg.KeyPath) == "" {
		fields["protocol_config.key_path"] = "Fraw 必须提供 key_path"
	}
	if n := len(cfg.CandidateIPs); n == 0 || n > frawMaxCandidates {
		fields["protocol_config.candidate_ips"] = "要填 1 到 16 个公网候选 IP"
		return
	}
	seen := map[netip.Addr]bool{}
	for _, text := range cfg.CandidateIPs {
		addr, err := netip.ParseAddr(strings.TrimSpace(text))
		addr = addr.Unmap()
		if err != nil || addr.Zone() != "" || addr.IsUnspecified() || addr.IsLoopback() || addr.IsMulticast() ||
			addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() {
			fields["protocol_config.candidate_ips"] = "候选 IP 不能是通配、回环、组播或链路本地地址"
			return
		}
		if seen[addr] {
			fields["protocol_config.candidate_ips"] = "候选 IP 不能重复"
			return
		}
		seen[addr] = true
	}
}

// validateHY3Mode 查 hy3_mode：只有 hy3 收；masque / auto 不能配任何混淆（标准客户端不混淆，pdnd 同样拒绝启动）。
func validateHY3Mode(fields map[string]string, nodeType, mode string, obfs map[string]any) {
	if mode == "" {
		return
	}
	if nodeType != "hy3" {
		fields["protocol_config.hy3_mode"] = "工作模式只在 HY3 节点上有，hysteria2 节点不收"
		return
	}
	switch mode {
	case "turbo":
	case "masque", "auto":
		if obfs != nil {
			fields["protocol_config.hy3_mode"] = "masque 与 auto 模式不能配混淆：标准 MASQUE 客户端不会混淆"
		}
	default:
		fields["protocol_config.hy3_mode"] = "工作模式只能是 turbo、masque 或 auto"
	}
}

// publicCandidate 报告地址能不能当对外入口：不是通配、回环、内网、组播或链路本地。
func publicCandidate(addr netip.Addr) bool {
	return addr.IsValid() && !addr.IsUnspecified() && !addr.IsLoopback() && !addr.IsPrivate() &&
		!addr.IsMulticast() && !addr.IsLinkLocalUnicast() && !addr.IsLinkLocalMulticast()
}

// FlessScope 是非对称 Fless 的 scope：不存库，按节点 id 派生，节点配置文档与订阅用同一个值。
func FlessScope(nodeID [16]byte) string {
	sum := sha256.Sum256(append([]byte("pandora/fless/scope/v1\x00"), nodeID[:]...))
	return hex.EncodeToString(sum[:16])
}

// nodeOnlyStrip 是三协议里节点端严格白名单不认、只给订阅用的键；配置文档下发前删掉。
var nodeOnlyStrip = map[string][]string{
	"fless": {"public_key"},
	"fraw":  {"candidate_ips", "server_name", "allow_insecure"},
}

// StripSubscriptionOnly 删掉节点端不读、只给订阅用的键（fless、fraw 的入站按白名单严格校验）。
func StripSubscriptionOnly(nodeType string, doc map[string]any) {
	for _, k := range nodeOnlyStrip[CanonicalType(nodeType)] {
		delete(doc, k)
	}
}
