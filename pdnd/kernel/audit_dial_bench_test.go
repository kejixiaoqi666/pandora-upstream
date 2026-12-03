package kernel

import (
	"context"
	"fmt"
	"testing"

	M "github.com/sagernet/sing/common/metadata"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
)

// 审计计数在数据面实际入口（routedDataPlane.DialTCP）上的开销：规则表 1 条 / 100 条、命中末条（拦截出站，
// 不真拨号），审计规则有 / 无。没有审计规则时应与不计审计同价；有审计规则时只多一次计数，不多过一遍规则表。
// 只用改前改后都有的接口，可以拷进基线比（bench-compare.sh -k kernel/audit_dial_bench_test.go）。
func BenchmarkRoutedDialAudit(b *testing.B) {
	for _, n := range []int{1, 100} {
		for _, audit := range []bool{false, true} {
			b.Run(fmt.Sprintf("rules=%d/audit=%v", n, audit), func(b *testing.B) {
				routes := make([]core.Route, 0, n)
				for i := range n - 1 {
					routes = append(routes, core.Route{Matcher: map[string]any{"domain": fmt.Sprintf("r%d.example.test", i)}, OutboundTag: BlockTag})
				}
				last := core.Route{Matcher: map[string]any{"domain_suffix": "hit.example.test"}, OutboundTag: BlockTag}
				if audit {
					last.Audit = 7
				}
				r, err := Build(&core.Routing{Routes: append(routes, last), Final: DirectTag})
				if err != nil {
					b.Fatal(err)
				}
				defer r.Close()
				p := &routedDataPlane{current: r, tag: "bench", audits: &auditStore{}}
				meta := route.Meta{Domain: "a.hit.example.test", Port: 443, Network: "tcp", UserID: 1}
				dst := M.ParseSocksaddrHostPort("a.hit.example.test", 443)
				ctx := context.Background()
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					if _, err := p.DialTCP(ctx, meta, dst); err == nil {
						b.Fatal("末条是拦截规则，应拨号失败")
					}
				}
				b.StopTimer()
				if hits := p.audits.take("bench"); audit != (len(hits) == 1 && hits[0].Hits == uint64(b.N)) {
					b.Fatalf("审计计数不对：audit=%v hits=%+v", audit, hits)
				}
			})
		}
	}
}
