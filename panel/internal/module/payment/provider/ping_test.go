package provider

import (
	"strings"
	"testing"
)

func TestGatewayMessage(t *testing.T) {
	long := strings.Repeat("长", 250)
	cases := map[string]string{
		`{"message":"Authentication is required"}`:              "Authentication is required",
		`{"code":-3,"msg":"KEY校验失败"}`:                           "KEY校验失败",
		`{"error":{"type":"invalid_request","message":"bad"}}`:  "bad",
		`{"errors":[{"message":"first"},{"message":"second"}]}`: "first",
		`[{"code":"x","message":"from array"}]`:                 "from array",
		`{"code":1}`:                                            "",
		"<html><body>502</body></html>":                         "",
		"plain\ttext\nreply from 192.0.2.10":                    "", // 不是 JSON 不回显
		`"just a json string"`:                                  "",
		`{"message":"tab\u0009here"}`:                           "tab here",
		`{"message":"` + long + `"}`:                            strings.Repeat("长", 200) + "…",
	}
	for in, want := range cases {
		if got := GatewayMessage([]byte(in)); got != want {
			t.Errorf("GatewayMessage(%.40q) = %.40q, want %.40q", in, got, want)
		}
	}
}

// LogSnippet 只进日志：非 JSON 也留，换行折成空格，截到 200 字节且不切断汉字。
func TestLogSnippet(t *testing.T) {
	if got := LogSnippet([]byte("<html>\r\n502 Bad Gateway\n</html>")); got != "<html>  502 Bad Gateway </html>" {
		t.Errorf("换行应折成空格：%q", got)
	}
	// 「长」占 3 字节：200 字节里放得下 66 个，第 67 个只剩 2 字节，整个丢掉
	if got := LogSnippet([]byte(strings.Repeat("长", 250))); got != strings.Repeat("长", 66) {
		t.Errorf("应截到 66 个完整的字：%d 字节", len(got))
	}
	if got := LogSnippet([]byte(" ok ")); got != "ok" {
		t.Errorf("短的原样（去首尾空白）：%q", got)
	}
}
