// Package tglink 校验 Telegram 群（频道）链接：订阅导入页「一键加入 TG 群」按钮用，后台订阅设置与分销商各填各的。
package tglink

import (
	"net/url"
	"strings"
)

// MaxLen 是链接长度上限（字节）。
const MaxLen = 200

// Normalize 校验并规整一条 TG 群链接：空串表示不显示（回空串、true）。
// 只收 https://t.me/… 或 https://telegram.me/…（公开群名或 + / joinchat 邀请码），
// 不带账号、端口、查询串与锚点，路径只许字母、数字、_、-、+、/——它原样放进导入页的链接里，分销商也能填，不能变成任意外链。
func Normalize(raw string) (string, bool) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", true
	}
	if len(v) > MaxLen {
		return "", false
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(v, "#") {
		return "", false
	}
	host := strings.ToLower(u.Host)
	if host != "t.me" && host != "telegram.me" {
		return "", false
	}
	p := strings.TrimPrefix(u.Path, "/")
	if p == "" || u.RawPath != "" {
		return "", false
	}
	for _, r := range p {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '+' || r == '/'
		if !ok {
			return "", false
		}
	}
	return "https://" + host + "/" + p, true
}

// Message 是校验不过时给用户看的话。
const Message = "要填 https://t.me/ 开头的群链接，最多 200 个字符"
