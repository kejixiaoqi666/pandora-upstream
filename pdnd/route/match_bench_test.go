package route

import (
	"fmt"
	"math/rand/v2"
	"net/netip"
	"testing"
)

// 本文件只用公开接口（CompileStrict、Match），bench-compare 用 -k 拷进基线提交对比改前改后。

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

// 大规则集：10 万条后缀 + 1 万条网段，放在同一条规则里。
func bigEngine(tb testing.TB) *Engine {
	tb.Helper()
	r := rand.New(rand.NewPCG(3, 4))
	sfx := make([]any, 0, 100000)
	for i := 0; i < 100000; i++ {
		sfx = append(sfx, fmt.Sprintf("s%d.example%d.com", i, i%977))
	}
	cidrs := make([]any, 0, 10000)
	for i := 0; i < 9000; i++ {
		cidrs = append(cidrs, fmt.Sprintf("%d.%d.%d.0/24", 1+r.IntN(220), r.IntN(256), r.IntN(256)))
	}
	for i := 0; i < 1000; i++ {
		cidrs = append(cidrs, fmt.Sprintf("2001:db8:%x:%x::/64", r.IntN(65536), r.IntN(65536)))
	}
	e, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"domain_suffix": sfx}, OutboundTag: "proxy"},
		{Matcher: map[string]any{"ip": cidrs}, OutboundTag: "proxy"},
	}, map[string]bool{"proxy": true, "direct": true}, "direct", nil)
	if err != nil {
		tb.Fatal(err)
	}
	return e
}

func BenchmarkMatchBigRuleSet(b *testing.B) {
	e := bigEngine(b)
	metas := []Meta{
		{Domain: "www.s777.example777.com", Port: 443, Network: "tcp"},       // 后缀命中
		{Domain: "cdn.static.unrelated-site.org", Port: 443, Network: "tcp"}, // 后缀不中、无 IP 走兜底
		{IP: netip.MustParseAddr("203.0.113.9"), Port: 443, Network: "tcp"},
		{IP: netip.MustParseAddr("2001:db8::1"), Port: 443, Network: "udp"},
	}
	for i, m := range metas {
		b.Run([]string{"suffix-hit", "suffix-miss", "v4", "v6"}[i], func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = e.Match(m)
			}
		})
	}
}

// NeedsSniff：没有用得上嗅探的规则时每条连接只多一次布尔判断；有 app_protocol 规则时过一遍规则表。
func BenchmarkNeedsSniff(b *testing.B) {
	outs := map[string]bool{"proxy": true, "block": true, "direct": true}
	plain, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"ip": []any{"10.0.0.0/8"}}, OutboundTag: "block"},
		{Matcher: map[string]any{"port": []any{25}}, OutboundTag: "block"},
	}, outs, "direct", nil)
	if err != nil {
		b.Fatal(err)
	}
	sniffing, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"port": []any{25}}, OutboundTag: "block"},
		{Matcher: map[string]any{"app_protocol": []any{"bittorrent"}}, OutboundTag: "block"},
	}, outs, "direct", nil)
	if err != nil {
		b.Fatal(err)
	}
	m := Meta{IP: netip.MustParseAddr("198.51.100.7"), Port: 443, Network: "tcp"}
	for name, e := range map[string]*Engine{"no-sniff-rules": plain, "app-protocol-rule": sniffing} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = e.NeedsSniff(m)
			}
		})
	}
}
