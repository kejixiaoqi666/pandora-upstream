package render

// Surge 整份配置，写法按 Surge 手册的 Proxy Policy 一节（https://manual.nssurge.com/policy/proxy.html）。
// 骨架与 Surfboard 同一套（surfboard.go 的 renderManagedProfile），单节点写法按 Surge 自己的：
// 字段之间用 `, `；VLESS 按手册 https://manual.nssurge.com/policies/vless.html 写（iOS 6.0.0+、Mac 6.12.0+），
// 老版本 Surge 没有这种节点，订阅里没有按版本区分；REALITY 只用于 VLESS，VMess、Trojan 仍然没有；h2、mKCP、XHTTP over HTTP/3 没有写法，一律跳过。
//
// 能连的组合只按手册写，手册没提的写法不猜：Shadowsocks 2022 多用户密钥（iPSK:uPSK）、Hysteria2 的 salamander 混淆
// 手册里都没有，这样的节点跳过，而不是写一条多半连不上的近似配置。

import (
	"strconv"
	"strings"
)

var defaultSurgeTemplate = `#!MANAGED-CONFIG {{subscribe_url}} interval=43200 strict=false

[General]
loglevel = notify
dns-server = system, 223.5.5.5, 119.29.29.29
skip-proxy = 127.0.0.1, 192.168.0.0/16, 10.0.0.0/8, 172.16.0.0/12, 100.64.0.0/10, localhost, *.local
proxy-test-url = http://www.gstatic.com/generate_204
internet-test-url = http://www.gstatic.com/generate_204
test-timeout = 5

[Proxy]
{{proxies}}

[Proxy Group]
{{proxy_groups}}

[Rule]
{{rules}}
` + applePushTextRules("", true) + `GEOIP,CN,DIRECT
FINAL,节点选择
`

func renderSurge(rc renderCtx) ([]byte, string, int) {
	return renderManagedProfile(rc, defaultSurgeTemplate, FormatSurge, nodeToSurge)
}

// nodeToSurge 在拼好一行后检查换行：Surge 一行一个节点，字段里的 \r/\n 会把配置拆成多行。
func nodeToSurge(n Node, uuid string) (string, string) {
	uuid = n.takeCredential(uuid)
	line, reason := surgeNodeLine(n, uuid)
	if line != "" && strings.ContainsAny(line, "\r\n") {
		return "", "字段里有换行，写不进 Surge 的一行"
	}
	return line, reason
}

const surgeSeparatorReason = "字段里有逗号，Surge 的一行写法没有转义"

// surgeTLSParts 是 TLS 类协议共用的 sni 与证书校验两个字段。
func surgeTLSParts(sni string, insecure bool) []string {
	var parts []string
	if sni != "" {
		parts = append(parts, "sni="+sni)
	}
	if insecure {
		parts = append(parts, "skip-cert-verify=true")
	}
	return parts
}

func surgeNodeLine(n Node, uuid string) (string, string) {
	port := strconv.Itoa(n.Port)
	name := n.Name

	switch n.Type {
	case "shadowsocks":
		// 节点端的 Shadowsocks 同一端口 TCP、UDP 都听（与 clash.go 的 udp: true 同一口径）
		method := ssMethod(n.Config)
		if isSS2022(method) {
			return "", "Surge 暂不支持 Shadowsocks 2022 多用户密钥（手册只给单个密钥写法）"
		}
		return name + " = ss, " + n.Host + ", " + port + ", encrypt-method=" + method + ", password=" + uuid + ", udp-relay=true", ""

	case "shadowtls":
		// ShadowTLS 只承载 TCP；内层 Shadowsocks 的密码是代理 UUID
		stlsSNI := shadowTLSHandshakeServer(n.Config)
		stlsPass := cfgStr(n.Config, "password", "")
		if hasFieldSeparator(stlsSNI, stlsPass) {
			return "", surgeSeparatorReason
		}
		parts := []string{
			name + " = ss", n.Host, port, "encrypt-method=" + ssMethod(n.Config), "password=" + uuid,
			"shadow-tls-password=" + stlsPass, "shadow-tls-sni=" + stlsSNI, "shadow-tls-version=3", "udp-relay=false",
		}
		return strings.Join(parts, ", "), ""

	case "vmess", "trojan":
		o := parseStream(n, uuid)
		if o.Unsupported != "" {
			return "", o.Unsupported
		}
		if o.Reality {
			return "", "Surge 不支持 REALITY"
		}
		if o.Network != "tcp" && o.Network != "ws" {
			return "", "Surge 不支持 " + o.Network + " 传输"
		}
		if hasFieldSeparator(o.Path, o.Host, o.SNI) {
			return "", surgeSeparatorReason
		}
		parts := []string{name + " = " + n.Type, n.Host, port}
		if n.Type == "vmess" {
			parts = append(parts, "username="+uuid)
		} else {
			parts = append(parts, "password="+uuid)
		}
		if o.Network == "ws" {
			parts = append(parts, "ws=true", "ws-path="+o.Path)
			if o.Host != "" {
				parts = append(parts, "ws-headers=Host:"+o.Host)
			}
		}
		if o.TLS {
			// Trojan 本身就是 TLS，手册里它没有 tls 开关
			if n.Type == "vmess" {
				parts = append(parts, "tls=true")
			}
			parts = append(parts, surgeTLSParts(o.SNI, o.Insecure)...)
		}
		if n.Type == "vmess" {
			parts = append(parts, "vmess-aead=true")
		}
		parts = append(parts, "udp-relay=true")
		return strings.Join(parts, ", "), ""

	case "vless":
		return surgeVLESSLine(n, uuid)

	case "hysteria2":
		if hysteria2ObfsPassword(n.Config) != "" {
			return "", "Surge 的 Hysteria2 没有 salamander 混淆"
		}
		h := parseTLSHints(n.Config)
		if hasFieldSeparator(h.SNI) {
			return "", surgeSeparatorReason
		}
		parts := []string{name + " = hysteria2", n.Host, port, "password=" + uuid}
		parts = append(parts, surgeTLSParts(h.SNI, h.Insecure)...)
		return strings.Join(parts, ", "), ""

	case "tuic":
		h := parseTLSHints(n.Config)
		if hasFieldSeparator(h.SNI) {
			return "", surgeSeparatorReason
		}
		parts := []string{name + " = tuic-v5", n.Host, port, "uuid=" + uuid, "password=" + uuid, "alpn=h3"}
		parts = append(parts, surgeTLSParts(h.SNI, h.Insecure)...)
		parts = append(parts, "udp-relay=true")
		return strings.Join(parts, ", "), ""

	case "anytls":
		if isAnyTLSReality(n.Config) {
			return "", anyTLSRealityOthers
		}
		if !anyTLSHasCertificate(n.Config) {
			return "", "AnyTLS 节点没有证书，节点端是明文而客户端强制 TLS"
		}
		h := parseTLSHints(n.Config)
		if hasFieldSeparator(h.SNI) {
			return "", surgeSeparatorReason
		}
		parts := []string{name + " = anytls", n.Host, port, "password=" + uuid}
		parts = append(parts, surgeTLSParts(h.SNI, h.Insecure)...)
		return strings.Join(parts, ", "), ""

	case "socks":
		proto := "socks5"
		var tls []string
		if cfgBool(n.Config, "tls") {
			proto = "socks5-tls"
			h := parseTLSHints(n.Config)
			if hasFieldSeparator(h.SNI) {
				return "", surgeSeparatorReason
			}
			tls = surgeTLSParts(h.SNI, h.Insecure)
		}
		udp := strings.EqualFold(cfgStr(n.Config, "network", ""), "udp")
		parts := []string{name + " = " + proto, n.Host, port, uuid, uuid}
		parts = append(parts, tls...)
		parts = append(parts, "udp-relay="+strconv.FormatBool(udp))
		return strings.Join(parts, ", "), ""

	case "http":
		proto := "http"
		var tls []string
		if cfgBool(n.Config, "tls") {
			proto = "https"
			h := parseTLSHints(n.Config)
			if hasFieldSeparator(h.SNI) {
				return "", surgeSeparatorReason
			}
			tls = surgeTLSParts(h.SNI, h.Insecure)
		}
		parts := []string{name + " = " + proto, n.Host, port, uuid, uuid}
		parts = append(parts, tls...)
		return strings.Join(parts, ", "), ""

	case "naive", "juicity", "mieru":
		return "", "Surge 没有 " + n.Type + " 节点"
	default:
		return "", "Surge 没有 " + n.Type + " 节点"
	}
}

// surgeVLESSLine 按 Surge 手册的 VLESS 一节写一行。手册列出的组合：RAW（无加密、TLS、REALITY）、WebSocket 与
// HTTPUpgrade（无加密、TLS）、gRPC（TLS、REALITY）、XHTTP（无加密、TLS、REALITY）；Vision 只配 RAW 且要 TLS 或 REALITY。
// 手册之外的组合（h2、mKCP、REALITY 配 ws）一律跳过，不写一条多半连不上的近似配置。
func surgeVLESSLine(n Node, uuid string) (string, string) {
	o := parseStream(n, uuid)
	if o.Unsupported != "" {
		return "", o.Unsupported
	}
	switch o.Network {
	case "tcp", "ws", "httpupgrade", "grpc", "xhttp":
	default:
		return "", "Surge 的 VLESS 不支持 " + o.Network + " 传输"
	}
	secured := o.TLS || o.Reality
	switch o.Network {
	case "ws", "httpupgrade":
		if o.Reality {
			return "", "Surge 的 VLESS 在 " + o.Network + " 传输上不支持 REALITY"
		}
	case "grpc":
		if !secured {
			return "", "Surge 的 VLESS 走 gRPC 必须有 TLS 或 REALITY"
		}
	}
	if o.Flow != "" && (o.Network != "tcp" || !secured) {
		return "", "Surge 的 VLESS Vision 流控只用于带 TLS 或 REALITY 的 RAW 传输"
	}
	if hasFieldSeparator(o.Path, o.Host, o.SNI, o.PublicKey, o.ShortID, o.ServiceName, o.Mode, o.Flow) {
		return "", surgeSeparatorReason
	}

	parts := []string{n.Name + " = vless", n.Host, strconv.Itoa(n.Port), "username=" + uuid}
	if o.Flow != "" {
		parts = append(parts, "flow="+o.Flow)
	}
	if o.Reality {
		parts = append(parts, "reality-public-key="+o.PublicKey)
		if o.ShortID != "" {
			parts = append(parts, "reality-short-id="+o.ShortID)
		}
	} else if o.TLS {
		parts = append(parts, "tls=true")
	}
	if secured {
		parts = append(parts, surgeTLSParts(o.SNI, o.Insecure)...)
	}
	switch o.Network {
	case "ws", "httpupgrade":
		parts = append(parts, "ws=true", "ws-path="+o.Path)
		if o.Network == "httpupgrade" {
			parts = append(parts, "ws-http-upgrade=true")
		}
		if o.Host != "" {
			parts = append(parts, "ws-headers=Host:"+o.Host)
		}
	case "grpc":
		// 节点端校验 :authority 等于下发的 Host，Surge 默认取 sni，显式写出才一致
		parts = append(parts, "grpc=true", "grpc-service-name="+o.ServiceName, "grpc-authority="+o.Host)
	case "xhttp":
		parts = append(parts, "xhttp=true", "xhttp-path="+o.Path, "xhttp-host="+o.Host)
		if o.Mode != "" && o.Mode != "auto" {
			parts = append(parts, "xhttp-mode="+o.Mode)
		}
	}
	parts = append(parts, "udp-relay=true")
	return strings.Join(parts, ", "), ""
}
