package app

// 仪表盘总览（GET v1/overview）每次重算的 SQL 条数固定：各属主模块一条聚合读，不随用户、套餐多少变（批 6.2）。

import (
	"context"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/reqstats"
)

func TestOverviewStatementCountPG(t *testing.T) {
	s := newStack(t)
	ctx := context.Background()
	overviewSQL := func() int64 {
		t.Helper()
		s.mr.Del("report:v1:overview") // 30 秒短缓存命中时一条 SQL 都不发，量的是重算
		stats := reqstats.New()
		if _, err := s.svc.report.Overview(reqstats.With(ctx, stats)); err != nil {
			t.Fatal(err)
		}
		return stats.SQLCount()
	}

	if _, err := s.svc.identity.CreateUser(ctx, "ov-"+randHex(8)+"@example.test", testPass); err != nil {
		t.Fatal(err)
	}
	s.plan(1000)
	small := overviewSQL()

	for range 3 {
		if _, err := s.svc.identity.CreateUser(ctx, "ov-"+randHex(8)+"@example.test", testPass); err != nil {
			t.Fatal(err)
		}
		s.plan(2000)
	}
	large := overviewSQL()

	if small != large {
		t.Fatalf("1 个用户 1 个套餐 %d 条，4 个用户 4 个套餐 %d 条：总览在逐行查", small, large)
	}
	if want := int64(12); large != want { // 2026-11-13 量得
		t.Errorf("总览 %d 条 SQL，钉住的是 %d（多出来先看是不是加了往返）", large, want)
	}
}
