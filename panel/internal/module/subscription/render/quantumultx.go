package render

// Quantumult X 节点订阅，一行一个节点，只含节点、不含分流配置；写法按 Quantumult X 公开的示例配置
// （https://github.com/crossutility/Quantumult-X/blob/master/sample.conf）里的 [server_local] 一节：
// `<协议>=<地址>:<端口>, 参数=值, …, tag=<名字>`。
//
// 能连的组合只按示例里出现的写法来：只有 Shadowsocks（经典 AEAD）、VMess、VLESS、Trojan、HTTP、SOCKS5；
// 传输只有 tcp 与 ws；Hysteria2、TUIC、AnyTLS、ShadowTLS 等没有对应写法，一律跳过。
// VLESS 的 Vision 与 REALITY 参数（vless-flow、reality-base64-pubkey、reality-hex-shortid）是按社区转换器的写法，
// 没经真机确认，见 .claude/rules/subscription-render.md。

import (
	"net"
	"strconv"
	"strings"
)

func renderQuantumultX(rc renderCtx) ([]byte, string, int) {
	info, real := rc.splitInfo()
	var realLines []string
	for _, n := range real {
		if line, _ := nodeToQuantumultX(n, rc.uuid); line != "" {
			realLines = append(realLines, line)
		}
	}
	lines := realLines
	if len(realLines) > 0 {
		var infoLines []string
		for _, n := range info {
			if line, _ := nodeToQuantumultX(n, rc.uuid); line != "" {
				infoLines = append(infoLines, line)
			}
		}
		lines = append(infoLines, realLines...)
	}
	return []byte(strings.Join(lines, "\n") + "\n"), "text/plain; charset=utf-8", len(realLines)
}

// nodeToQuantumultX 在拼好一行后检查换行：Quantumult X 一行一个节点，字段里的 \r/\n 会把配置拆成多行。
func nodeToQuantumultX(n Node, uuid string) (string, string) {
	uuid = n.takeCredential(uuid)
	line, reason := quantumultXNodeLine(n, uuid)
	if line != "" && strings.ContainsAny(line, "\r\n") {
		return "", "字段里有换行，写不进 Quantumult X 的一行"
	}
	return line, reason
}

const qxSeparatorReason = "字段里有逗号，Quantumult X 的一行写法没有转义"

// qxTLSParts 是 TLS 的证书校验与 SNI 两个字段；REALITY 不校验证书，只写 SNI。
func qxTLSParts(sni string, insecure, reality bool) []string {
	var parts []string
	if !reality {
		parts = append(parts, "tls-verification="+strconv.FormatBool(!insecure))
	}
	if sni != "" {
		parts = append(parts, "tls-host="+sni)
	}
	return parts
}

func qxTail(udp bool, name string) []string {
	return []string{"fast-open=false", "udp-relay=" + strconv.FormatBool(udp), "tag=" + name}
}

func quantumultXNodeLine(n Node, uuid string) (string, string) {
	addr := net.JoinHostPort(n.Host, strconv.Itoa(n.Port))

	switch n.Type {
	case "shadowsocks":
		// 节点端的 Shadowsocks 同一端口 TCP、UDP 都听（与 clash.go 的 udp: true 同一口径）
		method := ssMethod(n.Config)
		if isSS2022(method) {
			return "", "Quantumult X 暂不支持 Shadowsocks 2022 多用户密钥（示例配置只给单个密钥写法）"
		}
		parts := append([]string{"shadowsocks=" + addr, "method=" + method, "password=" + uuid}, qxTail(true, n.Name)...)
		return strings.Join(parts, ", "), ""

	case "vmess", "vless", "trojan":
		o := parseStream(n, uuid)
		if o.Unsupported != "" {
			return "", o.Unsupported
		}
		if o.Network != "tcp" && o.Network != "ws" {
			return "", "Quantumult X 不支持 " + o.Network + " 传输"
		}
		if o.Reality && (n.Type != "vless" || o.Network != "tcp") {
			return "", "Quantumult X 只有 VLESS over tcp 能用 REALITY"
		}
		if hasFieldSeparator(o.Path, o.Host, o.SNI, o.PublicKey, o.ShortID, o.Flow) {
			return "", qxSeparatorReason
		}
		secure := o.TLS || o.Reality
		var parts []string
		switch n.Type {
		case "vmess":
			parts = []string{"vmess=" + addr, "method=chacha20-ietf-poly1305", "password=" + uuid}
		case "vless":
			parts = []string{"vless=" + addr, "method=none", "password=" + uuid}
		default:
			parts = []string{"trojan=" + addr, "password=" + uuid}
		}
		switch {
		case o.Network == "ws" && secure:
			parts = append(parts, "obfs=wss", "obfs-host="+o.Host, "obfs-uri="+o.Path)
		case o.Network == "ws":
			parts = append(parts, "obfs=ws", "obfs-host="+o.Host, "obfs-uri="+o.Path)
		case secure && n.Type == "trojan":
			parts = append(parts, "over-tls=true")
		case secure:
			parts = append(parts, "obfs=over-tls")
		}
		if secure {
			sni := o.SNI
			// wss 的 SNI 缺省跟 obfs-host（CDN 回源的 Host），别的客户端缺省用服务器地址，这里写明
			if sni == "" && o.Network == "ws" && !strings.EqualFold(o.Host, n.Host) {
				sni = n.Host
			}
			parts = append(parts, qxTLSParts(sni, o.Insecure, o.Reality)...)
		}
		if o.Reality {
			parts = append(parts, "reality-base64-pubkey="+o.PublicKey)
			if o.ShortID != "" {
				parts = append(parts, "reality-hex-shortid="+o.ShortID)
			}
		}
		if n.Type == "vless" && o.Flow != "" {
			parts = append(parts, "vless-flow="+o.Flow)
		}
		parts = append(parts, qxTail(true, n.Name)...)
		return strings.Join(parts, ", "), ""

	case "socks", "http":
		parts := []string{n.Type + "=" + addr, "username=" + uuid, "password=" + uuid}
		if n.Type == "socks" {
			parts[0] = "socks5=" + addr
		}
		if cfgBool(n.Config, "tls") {
			h := parseTLSHints(n.Config)
			if hasFieldSeparator(h.SNI) {
				return "", qxSeparatorReason
			}
			parts = append(parts, "over-tls=true")
			parts = append(parts, qxTLSParts(h.SNI, h.Insecure, false)...)
		}
		udp := n.Type == "socks" && strings.EqualFold(cfgStr(n.Config, "network", ""), "udp")
		parts = append(parts, qxTail(udp, n.Name)...)
		return strings.Join(parts, ", "), ""

	default:
		return "", "Quantumult X 没有 " + n.Type + " 节点"
	}
}
