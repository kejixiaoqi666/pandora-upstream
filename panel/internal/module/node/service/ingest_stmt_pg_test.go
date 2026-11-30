package service

// 流量与在线入账每份上报发几条 SQL（批 4.3 把留档、汇总、在线来源拆进 usage 时钉住，与拆分前相同）：
// 多一次往返这里变红。扣量是假实现，subscription 那几条不在这里数（拆分没动它们）。

import (
	"context"
	"net/netip"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/reqstats"
)

func TestIngestStatementCountsPG(t *testing.T) {
	e, ctx := newTrafficEnv(t)
	f := newTrafficFixture(t, ctx, e)
	// 在线入账之后的认证来源记录在 security（4.5b 起），装真的才与拆分前同口径
	withSecurity(t, e)
	sqlOf := func(name string, fn func(context.Context) error) int64 {
		t.Helper()
		stats := reqstats.New()
		if err := fn(reqstats.With(ctx, stats)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return stats.SQLCount()
	}
	online := []OnlineEntry{{NodeID: f.n1, UID: f.uidA, IPs: []netip.Addr{netip.MustParseAddr("203.0.113.7")}}}
	got := map[string]int64{
		"traffic": sqlOf("流量首报", func(c context.Context) error {
			return e.svc.IngestTraffic(c, f.server, f.mixedReport("r-stmt"), f.members)
		}),
		"replay": sqlOf("流量重放", func(c context.Context) error {
			return e.svc.IngestTraffic(c, f.server, f.mixedReport("r-stmt"), f.members)
		}),
		// 没有 uid <= 0 条目的普通上报：与链式成员用量接线前相同，不多读库
		"plain": sqlOf("普通流量", func(c context.Context) error {
			return e.svc.IngestTraffic(c, f.server, TrafficReport{ReportID: "r-plain", Entries: []TrafficEntry{
				{NodeID: f.n1, UID: f.uidA, Upload: 1, Download: 2},
			}}, f.members)
		}),
		"online": sqlOf("在线", func(c context.Context) error { return e.svc.IngestOnline(c, f.server, online, f.members) }),
	}
	// 拆分前用同一份测试在 4.2b 的提交（cd0915a7e）上量过，三项一样（2026-11-12）
	// mixedReport 含 uid 0 的条目，所以比拆分前多 1 条：查它是不是链式的内部链路节点（chain_usage.go）；重放不走这一步
	want := map[string]int64{"traffic": 5, "plain": 4, "replay": 3, "online": 8}
	for k, w := range want {
		if got[k] != w {
			t.Fatalf("%s 发了 %d 条 SQL，期望 %d（全部：%v）", k, got[k], w, got)
		}
	}
}
