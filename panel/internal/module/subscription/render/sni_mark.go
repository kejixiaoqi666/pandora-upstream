package render

import (
	"regexp"
	"strings"
)

// 专属 SNI：订阅水印开关打开时，hy2 / tuic 线路的 SNI 按凭据拼进一个短码（HMAC 派生，见 service 的 sniMarkFor）。
// 节点记下握手里的 SNI，被墙前有人拿泄露的配置来试连时，按短码查回是哪份凭据。
// 只改客户端不校验证书（allow_insecure 或证书钉扎）的线路：改了 SNI 也照常连得上；
// 校验证书的线路（真域名证书、套 CF）和 Reality（服务端只认固定 SNI）都不改。

// SNIMarkLen 是短码长度：8 位小写 base32（40 位），几千份凭据里撞码的概率可以忽略。
const SNIMarkLen = 8

var sniMarkRe = regexp.MustCompile(`-([a-z2-7]{8})\.`)

// SNIMarkFromDigest 把一段摘要（至少 5 字节）变成短码。
func SNIMarkFromDigest(sum []byte) string {
	if len(sum) < 5 {
		return ""
	}
	return strings.ToLower(markEnc.EncodeToString(sum[:5]))
}

// sniMarkTypes 是会拼短码的协议：服务端不按 SNI 认人，只要客户端不校验证书就能改。
var sniMarkTypes = map[string]bool{"hysteria2": true, "tuic": true}

// MarkSNI 把短码拼进 SNI 的第一段：pkg-hkg-edge.appcli.net → pkg-hkg-edge-<码>.appcli.net；只有一段时接在末尾。
func MarkSNI(sni, mark string) string {
	if i := strings.IndexByte(sni, '.'); i > 0 {
		return sni[:i] + "-" + mark + sni[i:]
	}
	return sni + "-" + mark
}

// WithSNIMark 返回拼好短码的线路副本：只读 nodes（可能被缓存共享），改动的线路换一份新的 Config。
// 没有可改的线路时原样返回 nodes。
func WithSNIMark(nodes []Node, mark string) []Node {
	if mark == "" {
		return nodes
	}
	var out []Node
	for i, n := range nodes {
		sni := strings.TrimSpace(cfgStr(n.Config, "server_name", ""))
		if !sniMarkTypes[n.Type] || sni == "" || (!cfgBool(n.Config, "allow_insecure") && selfCertPin(n.Config) == "") {
			continue
		}
		if out == nil {
			out = append(make([]Node, 0, len(nodes)), nodes...)
		}
		cfg := make(map[string]any, len(n.Config))
		for k, v := range n.Config {
			cfg[k] = v
		}
		cfg["server_name"] = MarkSNI(sni, mark)
		out[i].Config = cfg
	}
	if out == nil {
		return nodes
	}
	return out
}

// ExtractSNIMarks 从一段文本（节点日志、抓包记录）里找出所有像短码的片段，去重；真伪由调用方比对凭据。
func ExtractSNIMarks(text string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, m := range sniMarkRe.FindAllStringSubmatch(strings.ToLower(text), -1) {
		if _, dup := seen[m[1]]; dup {
			continue
		}
		seen[m[1]] = struct{}{}
		out = append(out, m[1])
	}
	return out
}
