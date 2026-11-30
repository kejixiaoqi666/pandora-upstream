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
		"plain\ttext\nreply":                                    "plain text reply",
		`{"message":"` + long + `"}`:                            strings.Repeat("长", 200) + "…",
	}
	for in, want := range cases {
		if got := GatewayMessage([]byte(in)); got != want {
			t.Errorf("GatewayMessage(%.40q) = %.40q, want %.40q", in, got, want)
		}
	}
}
