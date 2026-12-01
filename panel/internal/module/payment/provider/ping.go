package provider

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Pinger 由能做连通测试的渠道实现：用当前凭据向渠道发一个只读请求（不建单、不改渠道侧任何东西）。
// 返回渠道的原话（对端给的说明，没有为空串）；连不上、凭据不对时 err 非空，原话仍尽量带上。
type Pinger interface {
	Ping(ctx context.Context) (gatewayMessage string, err error)
}

// HTTPError 是渠道回了非成功的状态码。Error() 只有我方的简短说明（进日志）；Message 是从响应体取出的渠道原话。
type HTTPError struct {
	Text    string
	Status  int
	Message string
}

func (e *HTTPError) Error() string { return e.Text }

// gatewayMessageMax 是渠道原话的长度上限（字符）。
const gatewayMessageMax = 200

// GatewayMessage 从渠道响应体里取一句原话：JSON 时依次找 message、msg、error（字符串或带 message 的对象）、
// detail、title、errors[0].message。不是 JSON 时返回空串：纯文本与 HTML 可能是错误页、代理页，原样回显会把对端
// 页面里的地址、版本等带进后台，只取 JSON 里明确是说明的字段。去掉控制字符，超长截断；取不到返回空串。
func GatewayMessage(body []byte) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) == nil {
		return cleanMessage(messageFrom(obj))
	}
	var arr []map[string]json.RawMessage
	if json.Unmarshal(body, &arr) == nil && len(arr) > 0 {
		return cleanMessage(messageFrom(arr[0]))
	}
	return ""
}

// logSnippetMax 是 LogSnippet 的长度上限（字节）。
const logSnippetMax = 200

// LogSnippet 是响应体的纯文本截短版，只用于日志（排查渠道回了什么）：前 200 字节（不切断 UTF-8 字符），
// 控制字符（含换行）换成空格。不进接口响应：纯文本、HTML 错误页可能带对端地址与版本，回给后台与用户的只有 GatewayMessage。
func LogSnippet(body []byte) string {
	if len(body) > logSnippetMax {
		body = body[:logSnippetMax]
		for len(body) > 0 && !utf8.Valid(body) {
			body = body[:len(body)-1]
		}
	}
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, string(body)))
}

func messageFrom(obj map[string]json.RawMessage) string {
	for _, k := range []string{"message", "msg", "error", "detail", "title"} {
		raw, ok := obj[k]
		if !ok {
			continue
		}
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			return s
		}
		var nested map[string]json.RawMessage
		if json.Unmarshal(raw, &nested) == nil {
			if m := messageFrom(nested); m != "" {
				return m
			}
		}
	}
	var errsArr []map[string]json.RawMessage
	if raw, ok := obj["errors"]; ok && json.Unmarshal(raw, &errsArr) == nil && len(errsArr) > 0 {
		return messageFrom(errsArr[0])
	}
	return ""
}

func cleanMessage(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > gatewayMessageMax {
		s = string(r[:gatewayMessageMax]) + "…"
	}
	return s
}
