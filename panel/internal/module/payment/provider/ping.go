package provider

import (
	"context"
	"encoding/json"
	"strings"
	"unicode"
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
// detail、title、errors[0].message；不是 JSON 时取纯文本（像 HTML 的不要）。去掉控制字符，超长截断；取不到返回空串。
func GatewayMessage(body []byte) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) == nil {
		return cleanMessage(messageFrom(obj))
	}
	var arr []map[string]json.RawMessage
	if json.Unmarshal(body, &arr) == nil && len(arr) > 0 {
		return cleanMessage(messageFrom(arr[0]))
	}
	text := strings.TrimSpace(string(body))
	if strings.HasPrefix(text, "<") {
		return ""
	}
	return cleanMessage(text)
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
