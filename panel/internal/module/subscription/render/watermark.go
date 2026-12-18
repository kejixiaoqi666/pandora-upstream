package render

import (
	"bytes"
	"encoding/base32"
	"regexp"
	"strings"
)

// 订阅水印：每份凭据一个固定的标记（HMAC 派生，见 service 的 markFor），嵌进订阅正文。
// 订阅被贴到网上或发给别人时，用标记查回是哪份凭据、哪个账号。不改节点、不改分流，客户端看不出：
//   - Clash、Stash、Surge、Surfboard：第一行后面加一行注释（Surge 的托管头必须留在第一行）；
//   - sing-box：outbounds 里加一个没人引用的 direct，标记当 tag；
//   - 其余格式（URI 列表、Loon、Quantumult X、SIP008）不加：要加只能塞一个假节点，用户会在列表里看到，不值得。

// WatermarkPrefix 是标记的固定前缀，提取时靠它认。
const WatermarkPrefix = "pdwm-"

var (
	markRe     = regexp.MustCompile(WatermarkPrefix + `[a-z2-7]{16}`)
	outboundRe = regexp.MustCompile(`"outbounds"\s*:\s*\[\s*`)
	markEnc    = base32.StdEncoding.WithPadding(base32.NoPadding)
)

// MarkFromDigest 把一段摘要（至少 10 字节）变成标记：前缀加 16 位小写 base32。
func MarkFromDigest(sum []byte) string {
	if len(sum) < 10 {
		return ""
	}
	return WatermarkPrefix + strings.ToLower(markEnc.EncodeToString(sum[:10]))
}

// WatermarkFormat 报告这个格式是否会带水印。
func WatermarkFormat(f Format) bool {
	switch f {
	case FormatClash, FormatClashPremium, FormatStash, FormatSurge, FormatSurfboard, FormatSingbox, FormatShadowrocketConfig:
		return true
	}
	return false
}

// Watermark 把标记写进正文；不支持的格式或写不进去（找不到插入点）原样返回。
func Watermark(body []byte, f Format, mark string) []byte {
	if mark == "" || !markRe.MatchString(mark) || !WatermarkFormat(f) {
		return body
	}
	if f == FormatSingbox {
		loc := outboundRe.FindIndex(body)
		if loc == nil {
			return body
		}
		item := `{"type":"direct","tag":"` + mark + `"}`
		if rest := bytes.TrimLeft(body[loc[1]:], " \t\r\n"); len(rest) > 0 && rest[0] != ']' {
			item += ","
		}
		out := make([]byte, 0, len(body)+len(item))
		out = append(out, body[:loc[1]]...)
		out = append(out, item...)
		return append(out, body[loc[1]:]...)
	}
	line := "# " + mark + "\n"
	i := bytes.IndexByte(body, '\n')
	if i < 0 {
		return append(append(append([]byte{}, body...), '\n'), []byte(line)...)
	}
	out := make([]byte, 0, len(body)+len(line))
	out = append(out, body[:i+1]...)
	out = append(out, line...)
	return append(out, body[i+1:]...)
}

// ExtractMarks 从一段文本里找出所有水印标记（去重，保持出现顺序）。
func ExtractMarks(text string) []string {
	var out []string
	seen := map[string]struct{}{}
	for _, m := range markRe.FindAllString(text, -1) {
		if _, dup := seen[m]; dup {
			continue
		}
		seen[m] = struct{}{}
		out = append(out, m)
	}
	return out
}
