package service

// 后台节点列表（GET v1/nodes）每次的 SQL 条数与行数无关：一页 + 各项批量读，不逐行查（批 6.2）。
// 套餐用量走假 catalog（invListCatalog），不发 SQL，所以这里不含 catalog 那一条。

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/reqstats"
)

func TestNodeListStatementCountPG(t *testing.T) {
	e, _, ctx := newInvListEnv(t)
	listSQL := func() int64 {
		t.Helper()
		stats := reqstats.New()
		rows, _, err := e.svc.QueryNodes(reqstats.With(ctx, stats), NodeQuery{Search: e.tag, IncludeRetired: true, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 0 {
			t.Fatal("列表为空，量不出条数")
		}
		return stats.SQLCount()
	}

	invPooledActive(t, e, ctx, "stmt-a", "a", 23001)
	invPooledActive(t, e, ctx, "stmt-b", "b", 23002)
	small := listSQL()

	for i, name := range []string{"c", "d", "e", "f"} {
		srv, _ := invPooledActive(t, e, ctx, "stmt-"+name, name, 23003+i)
		e.ssNode(t, ctx, srv.ID, name+"-draft", 23101+i)
	}
	large := listSQL()

	if small != large {
		t.Fatalf("2 台服务器 2 个节点 %d 条，6 台 10 个节点 %d 条：列表在逐行查", small, large)
	}
	if want := int64(11); large != want { // 2026-11-13 量得 10；11-18 配置文档读入口链式成员加 1 条
		t.Errorf("节点列表 %d 条 SQL，钉住的是 %d（多出来先看是不是加了往返）", large, want)
	}
}
