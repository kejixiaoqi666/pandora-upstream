package render

import (
	"encoding/hex"
	"regexp"
	"strings"
)

// Reality 专属 short_id：订阅水印开关打开时，Reality 线路的 short_id 改成「原 short_id 前 4 字节 + 4 字节凭据码」
// （码由 service 的 sidMarkFor 按凭据 HMAC 派生），节点端认这种写法并把它记进日志，按码查回是哪份凭据。
// SNI 不能改（服务端只认固定 server_names，且 SNI 会原样出现在线路上）；short_id 在加密的认证信封里，线路上看不到。
// 只改节点端声明了能力的服务器上的线路（Node.RealitySIDMark，见 node 模块 reality_sid_gate.go），
// 且只改不超过 4 字节（8 位十六进制）的原 short_id，更长的原样保留。

// SIDMarkLen 是凭据码的十六进制长度（4 字节）。
const SIDMarkLen = 8

// sidMarkRe 认日志或配置里的专属 short_id：键名 short_id / short-id / sid，值是 16 位十六进制。
var sidMarkRe = regexp.MustCompile(`(?i)(?:short[_-]id|\bsid)["']?\s*[=:]\s*["']?([0-9a-f]{16})\b`)

// SIDMarkFromDigest 把一段摘要（至少 4 字节）变成凭据码；全零时末字节置 1（全零的码节点端当作没带码）。
func SIDMarkFromDigest(sum []byte) string {
	if len(sum) < 4 {
		return ""
	}
	b := [4]byte{sum[0], sum[1], sum[2], sum[3]}
	if b == [4]byte{} {
		b[3] = 1
	}
	return hex.EncodeToString(b[:])
}

// sidMarkTypes 是会带 Reality 的协议。
var sidMarkTypes = map[string]bool{"vless": true, "trojan": true, "vmess": true}

// MarkShortID 把凭据码接在原 short_id 后面；原值超过 8 位或不是十六进制时返回 ok=false。
func MarkShortID(sid, mark string) (string, bool) {
	sid = strings.ToLower(strings.TrimSpace(sid))
	if len(sid) > SIDMarkLen || len(sid)%2 != 0 || len(mark) != SIDMarkLen {
		return "", false
	}
	if _, err := hex.DecodeString(sid); err != nil {
		return "", false
	}
	return sid + strings.Repeat("0", SIDMarkLen-len(sid)) + mark, true
}

// WithSIDMark 返回改好 short_id 的线路副本：只读 nodes（可能被缓存共享），改动的线路换一份新的 Config。
// 没有可改的线路时原样返回 nodes。short_ids 的个数与顺序不变，按用户挑选的那一项（pickForUser）也不变。
func WithSIDMark(nodes []Node, mark string) []Node {
	if len(mark) != SIDMarkLen {
		return nodes
	}
	var out []Node
	for i, n := range nodes {
		if !n.RealitySIDMark || !sidMarkTypes[n.Type] || !strings.EqualFold(strings.TrimSpace(cfgStr(n.Config, "security", "")), "reality") {
			continue
		}
		sids := cfgStrings(n.Config, "short_ids")
		marked := make([]any, len(sids))
		changed := false
		for j, sid := range sids {
			if m, ok := MarkShortID(sid, mark); ok {
				marked[j], changed = m, true
			} else {
				marked[j] = sid
			}
		}
		if !changed {
			continue
		}
		if out == nil {
			out = append(make([]Node, 0, len(nodes)), nodes...)
		}
		cfg := make(map[string]any, len(n.Config))
		for k, v := range n.Config {
			cfg[k] = v
		}
		cfg["short_ids"] = marked
		out[i].Config = cfg
	}
	if out == nil {
		return nodes
	}
	return out
}

// ExtractSIDMarks 从一段文本（节点日志、订阅配置）里找出所有专属 short_id 的凭据码（后 8 位），去重；真伪由调用方比对凭据。
func ExtractSIDMarks(text string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, m := range sidMarkRe.FindAllStringSubmatch(text, -1) {
		code := strings.ToLower(m[1][SIDMarkLen:])
		if code == "00000000" {
			continue
		}
		if _, dup := seen[code]; dup {
			continue
		}
		seen[code] = struct{}{}
		out = append(out, code)
	}
	return out
}
