package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// benchService 造一个带 n 条各类名单的快照（IP 段、UA 关键词、令牌），模拟名单变长后的热路径。
func benchService(n int) *Service {
	rules := make([]model.Rule, 0, 3*n)
	for i := 0; i < n; i++ {
		rules = append(rules,
			rule(KindIP, ActionDeny, ScopeAll, fmt.Sprintf("10.%d.%d.0/24", i/250, i%250)),
			rule(KindUA, ActionDeny, ScopeSubscription, fmt.Sprintf("badbot-%04d", i)),
			rule(KindToken, ActionDeny, ScopeSubscription, fmt.Sprintf("leaked-token-%06d", i)),
		)
	}
	return newTestService(ModeMonitor, 0, nil, rules...)
}

func benchCheck(b *testing.B, n int) {
	s := benchService(n)
	ctx := context.Background()
	const ua = "clash-verge/v2.0.3 Mozilla/5.0 (Windows NT 10.0; Win64; x64)"
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			s.Check(ctx, ScopeSubscription, "198.51.100.7", ua, "a-normal-subscription-token")
		}
	})
}

func BenchmarkCheckPass10(b *testing.B)    { benchCheck(b, 10) }
func BenchmarkCheckPass1000(b *testing.B)  { benchCheck(b, 1000) }
func BenchmarkCheckPass10000(b *testing.B) { benchCheck(b, 10000) }
