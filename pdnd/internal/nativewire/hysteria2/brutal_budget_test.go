package hysteria2

import "testing"

func TestBudgetShare(t *testing.T) {
	cases := []struct {
		capBPS uint64
		n      int
		want   uint64
	}{
		{6_250_000, 1, 6_250_000},
		{6_250_000, 2, 3_125_000},
		{6_250_000, 10, 625_000},
		{6_250_000, 100, minBrutalShareBPS},
		{0, 3, minBrutalShareBPS},
	}
	for _, tc := range cases {
		if got := budgetShare(tc.capBPS, tc.n); got != tc.want {
			t.Fatalf("budgetShare(%d, %d) = %d, want %d", tc.capBPS, tc.n, got, tc.want)
		}
	}
}

func TestBrutalAllot(t *testing.T) {
	// 份额永远不超过这条连接自己的 base。
	if got := brutalAllot(20_000_000, 3_125_000); got != 3_125_000 {
		t.Fatalf("allot=%d, want 3125000", got)
	}
	if got := brutalAllot(2_000_000, 3_125_000); got != 2_000_000 {
		t.Fatalf("allot=%d, want 2000000", got)
	}
}

// TestBrutalBudgetSharesAcrossConnections 覆盖 join / leave 的接线：
// 同一用户第一条连接拿满 cap，第二条进来后两条一起缩到 cap/2，
// 一条离开后剩下的回到满额。控制器用零值（cur=0）时 setDeclared 只改
// declared、不碰 conn，所以不需要真连接即可断言份额。
func TestBrutalBudgetSharesAcrossConnections(t *testing.T) {
	const capBPS = 6_250_000 // 50 Mbps

	b := newBrutalBudget[string]()
	ctrl1 := &brutalController{}
	m1 := &brutalMember{base: capBPS, ctrl: ctrl1}

	if got := b.join("u", m1, capBPS); got != capBPS {
		t.Fatalf("第一条连接份额=%d，想要 %d", got, capBPS)
	}
	m1.attach(ctrl1)
	if ctrl1.declared != capBPS {
		t.Fatalf("第一条 declared=%d，想要 %d", ctrl1.declared, capBPS)
	}

	ctrl2 := &brutalController{}
	m2 := &brutalMember{base: capBPS}
	if got := b.join("u", m2, capBPS); got != capBPS/2 {
		t.Fatalf("第二条连接份额=%d，想要 %d", got, capBPS/2)
	}
	m2.attach(ctrl2)
	if ctrl1.declared != capBPS/2 || ctrl2.declared != capBPS/2 {
		t.Fatalf("两条连接 declared=%d/%d，想要都 %d",
			ctrl1.declared, ctrl2.declared, capBPS/2)
	}

	// 另一条连接离开：剩下的回到满额。份额只降不升是控制器自己的规则，
	// 这里 setDeclared 抬高 declared 是允许的（回升由试探周期走）。
	b.leave("u", m2, capBPS)
	if ctrl1.declared != capBPS {
		t.Fatalf("离开后 declared=%d，想要 %d", ctrl1.declared, capBPS)
	}

	// 不同用户互不影响。
	other := &brutalMember{base: capBPS, ctrl: &brutalController{}}
	if got := b.join("v", other, capBPS); got != capBPS {
		t.Fatalf("另一个用户份额=%d，想要 %d", got, capBPS)
	}
	if ctrl1.declared != capBPS {
		t.Fatalf("另一个用户加入后 u 的 declared 变成 %d", ctrl1.declared)
	}
}
