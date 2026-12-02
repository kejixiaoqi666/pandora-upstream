package route

import "testing"

func TestAuditOf(t *testing.T) {
	outs := map[string]bool{"block": true, "direct": true}
	e, err := CompileStrict([]RawRule{
		{Matcher: map[string]any{"domain": "a.test"}, OutboundTag: "direct"},
		{Matcher: map[string]any{"domain_suffix": "test"}, OutboundTag: "block", Audit: 12},
	}, outs, "direct", nil)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		domain string
		want   int64
	}{
		{"a.test", 0},      // 首条命中的规则不审计，后面的审计规则不算
		{"b.test.", 12},    // 结尾的点与大小写同 Match
		{"B.TEST", 12},     //
		{"example.org", 0}, // 走 final
	}
	for _, c := range cases {
		if got := e.AuditOf(Meta{Domain: c.domain, Network: "tcp"}); got != c.want {
			t.Errorf("%s: AuditOf=%d，应为 %d", c.domain, got, c.want)
		}
	}
	plain, err := CompileStrict([]RawRule{{Matcher: map[string]any{"domain": "a.test"}, OutboundTag: "block"}}, outs, "direct", nil)
	if err != nil || plain.hasAudit || plain.AuditOf(Meta{Domain: "a.test"}) != 0 {
		t.Fatalf("没有审计规则时应直接返回 0：err=%v", err)
	}
	if _, err := CompileStrict([]RawRule{{OutboundTag: "block", Audit: -1}}, outs, "direct", nil); err == nil {
		t.Fatal("负的审计编号应拒绝")
	}
}
