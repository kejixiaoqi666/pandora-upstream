package route

import "testing"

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
