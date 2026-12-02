package kernel

import (
	"testing"

	"github.com/aegispanel/nodeagent/route"
)

func TestAuditStoreCountsPerTagAndDrains(t *testing.T) {
	var s auditStore
	s.add("a", 7, 3)
	s.add("a", 7, 3)
	s.add("a", 5, 3)
	s.add("b", 7, 3)
	got := s.take("a")
	if len(got) != 2 || got[0].UserID != 5 || got[0].Hits != 1 || got[1].UserID != 7 || got[1].Hits != 2 {
		t.Fatalf("a 的计数不对：%+v", got)
	}
	if again := s.take("a"); again != nil {
		t.Fatalf("取走后应清零：%+v", again)
	}
	if b := s.take("b"); len(b) != 1 || s.n != 0 {
		t.Fatalf("b 应单独计、取完条目数归零：%+v n=%d", b, s.n)
	}
}

func TestAuditStoreCapsNewKeys(t *testing.T) {
	var s auditStore
	for i := range maxAuditKeys {
		s.add("a", int64(i+1), 1)
	}
	s.add("a", 1, 1)              // 已有的照常累加
	s.add("a", maxAuditKeys+1, 1) // 新组合超限丢弃
	if s.n != maxAuditKeys || s.dropped != 1 || s.byTag["a"][auditKey{uid: 1, id: 1}] != 2 {
		t.Fatalf("上限处理不对：n=%d dropped=%d", s.n, s.dropped)
	}
}

func TestCountAuditUsesFirstMatchingRule(t *testing.T) {
	engine, err := route.CompileStrict([]route.RawRule{
		{Matcher: map[string]any{"domain_suffix": "bt.test"}, OutboundTag: "block", Audit: 4},
		{Matcher: map[string]any{"port": "6881"}, OutboundTag: "block"},
	}, map[string]bool{"block": true, "direct": true}, "direct", nil)
	if err != nil {
		t.Fatal(err)
	}
	var s auditStore
	p := &routedDataPlane{tag: "in", audits: &s}
	r := &Runtime{engine: engine}
	meta := route.Meta{UserID: 9, Domain: "x.bt.test", Port: 443, Network: "tcp"}
	p.countAudit(r, meta)
	p.countAudit(r, meta)
	p.countAudit(r, route.Meta{UserID: 9, Domain: "other.test", Port: 6881, Network: "tcp"}) // 首条命中的规则不审计
	p.countAudit(r, route.Meta{UserID: 0, Domain: "x.bt.test", Port: 443, Network: "tcp"})   // 账号未知不计
	got := s.take("in")
	if len(got) != 1 || got[0].UserID != 9 || got[0].AuditID != 4 || got[0].Hits != 2 {
		t.Fatalf("计数不对：%+v", got)
	}
}
