package route

import (
	"net/netip"
	"testing"
)

// 线上常见的小规则表：索引改动不能让这种情况变慢。
func BenchmarkMatchSmallRuleSet(b *testing.B) {
	e, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"domain_suffix": []any{"openai.com", "chatgpt.com", "anthropic.com"}}, OutboundTag: "proxy"},
		{Matcher: map[string]any{"ip": []any{"10.0.0.0/8", "192.168.0.0/16", "172.16.0.0/12"}}, OutboundTag: "block"},
		{Matcher: map[string]any{"port": []any{25}}, OutboundTag: "block"},
	}, map[string]bool{"proxy": true, "block": true, "direct": true}, "direct", nil)
	if err != nil {
		b.Fatal(err)
	}
	for name, m := range map[string]Meta{
		"domain-miss": {Domain: "www.google.com", Port: 443, Network: "tcp"},
		"domain-hit":  {Domain: "api.openai.com", Port: 443, Network: "tcp"},
		"ip-miss":     {IP: netip.MustParseAddr("198.51.100.7"), Port: 443, Network: "tcp"},
	} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = e.Match(m)
			}
		})
	}
}
