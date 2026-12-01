package kernel

import "testing"

// 计数按入站分开、取走即清零；条目到上限后新组合不计，已有的照常累加，取走后又能计新的。
func TestAuditStoreCapsAndDrains(t *testing.T) {
	var s auditStore
	for i := range maxAuditKeys {
		s.add("a", int64(i+1), 1)
	}
	s.add("a", 1, 1)
	s.add("b", maxAuditKeys+1, 1)
	if s.n != maxAuditKeys || s.byTag["a"][auditKey{uid: 1, id: 1}] != 2 || len(s.byTag["b"]) != 0 {
		t.Fatalf("上限处理不对：n=%d", s.n)
	}
	got := s.take("a")
	if len(got) != maxAuditKeys || got[0].UserID != 1 || got[0].Hits != 2 || got[1].UserID != 2 {
		t.Fatalf("应按账号排序取出：%d 条，首条 %+v", len(got), got[0])
	}
	if s.n != 0 || s.take("a") != nil {
		t.Fatal("取走后应清零")
	}
	s.add("b", 5, 9)
	if b := s.take("b"); len(b) != 1 || b[0].AuditID != 9 || b[0].Hits != 1 {
		t.Fatalf("清零后应能计新的：%+v", b)
	}
}
