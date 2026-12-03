package route

import (
	"net/netip"
	"testing"
)

// MatchAudit 与 Match 同一次匹配：出站与 Match 相同，编号取首条命中的规则；排在前面的不审计规则先命中就是 0，走 final 也是 0。
func TestMatchAudit(t *testing.T) {
	outs := map[string]bool{"block": true, "direct": true}
	e, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"domain": "a.test"}, OutboundTag: "direct"},
		{Matcher: map[string]any{"domain_suffix": "test"}, OutboundTag: "block", Audit: 12},
		{Matcher: map[string]any{"port": "6881"}, OutboundTag: "block", Audit: 13},
	}, outs, "direct", nil)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		domain string
		port   uint16
		want   int64
	}{
		{"a.test", 443, 0},        // 首条命中的规则不审计，后面的审计规则不算
		{"a.test", 6881, 0},       // 同上，端口规则排在后面
		{"b.test.", 443, 12},      // 结尾的点与大小写同 Match
		{"B.TEST", 6881, 12},      // 两条审计规则都中，取前面的
		{"example.org", 6881, 13}, // 只中端口规则
		{"example.org", 443, 0},   // 走 final
	}
	for _, c := range cases {
		m := Meta{Domain: c.domain, Port: c.port, Network: "tcp"}
		tag, got := e.MatchAudit(m)
		if got != c.want || tag != e.Match(m) {
			t.Errorf("%s:%d：MatchAudit=(%s, %d)，应为 (%s, %d)", c.domain, c.port, tag, got, e.Match(m), c.want)
		}
	}
	plain, err := CompileStrict([]RawRule{{Matcher: map[string]any{"domain": "a.test"}, OutboundTag: "block"}}, outs, "direct", nil)
	if tag, id := plain.MatchAudit(Meta{Domain: "a.test"}); err != nil || plain.hasAudit || tag != "block" || id != 0 {
		t.Fatalf("没有审计规则时应直接返回 0：err=%v", err)
	}
	if _, err := CompileStrict([]RawRule{{OutboundTag: "block", Audit: -1}}, outs, "direct", nil); err == nil {
		t.Fatal("负的审计编号应拒绝")
	}
}

// 带审计的 IP 段规则对带 zone 的 IPv6 目标同样计命中：MatchAudit 与 Match 一样先去 zone（Engine.target），
// 否则 ipSet 对带 zone 的地址不命中，写成 ::1%lo 既绕过这条规则、也计不到审计。「域名」字段里的 ::1%lo 走
// targetIPs.lookup 认字面量（要装了解析器，这里装一个什么都答不出的，证明没去问它）。
func TestMatchAuditZonedIPv6(t *testing.T) {
	e, err := CompileStrict([]RawRule{{Matcher: map[string]any{"ip_cidr": "::1/128"}, OutboundTag: "block", Audit: 31}},
		map[string]bool{"block": true, "direct": true}, "direct", nil)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	none := func(string) []netip.Addr { asked++; return nil }
	for _, m := range []Meta{
		{IP: netip.MustParseAddr("::1%lo"), Network: "tcp"},
		{IP: netip.MustParseAddr("::1%1"), Network: "tcp"},
		{Domain: "::1%lo", ResolveIP: none, Network: "tcp"},
		{Domain: "[::1%lo]", ResolveIP: none, Network: "tcp"},
	} {
		if tag, id := e.MatchAudit(m); tag != "block" || id != 31 {
			t.Errorf("%v / %q：MatchAudit=(%s, %d)，应为 (block, 31)", m.IP, m.Domain, tag, id)
		}
	}
	if asked != 0 {
		t.Fatalf("IP 字面量不该问解析器，问了 %d 次", asked)
	}
}
