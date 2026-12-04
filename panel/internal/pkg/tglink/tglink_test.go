package tglink

import (
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	ok := map[string]string{
		"":                                  "",
		"   ":                               "",
		"https://t.me/example_group":        "https://t.me/example_group",
		" https://T.ME/+AbCdEf-123 ":        "https://t.me/+AbCdEf-123",
		"https://telegram.me/joinchat/AbC_": "https://telegram.me/joinchat/AbC_",
	}
	for in, want := range ok {
		got, valid := Normalize(in)
		if !valid || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q, true", in, got, valid, want)
		}
	}
	bad := []string{
		"http://t.me/group",
		"t.me/group",
		"tg://resolve?domain=group",
		"https://t.me/",
		"https://t.me",
		"https://evil.example/t.me/group",
		"https://t.me.evil.example/group",
		"https://user@t.me/group",
		"https://t.me:8443/group",
		"https://t.me/group?start=1",
		"https://t.me/group#x",
		"https://t.me/gr%20oup",
		"https://t.me/gr\"oup",
		"https://t.me/<script>",
		"javascript:alert(1)",
		"https://t.me/" + strings.Repeat("a", MaxLen),
	}
	for _, in := range bad {
		if got, valid := Normalize(in); valid {
			t.Errorf("Normalize(%q) = %q, true; want invalid", in, got)
		}
	}
}
