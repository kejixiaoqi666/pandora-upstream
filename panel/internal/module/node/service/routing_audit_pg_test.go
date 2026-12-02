package service

// 分流规则审计名的保存、回显与下发（routing_audit.go）的 PostgreSQL 集成测试。

import (
	"testing"

	accessrepo "github.com/aegispanel/aegis/internal/module/access/repo"
	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
)

func TestRoutingAuditNameRoundTripPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	g0, err := e.svc.GetGlobalRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r := rule(`{"port":[6881]}`, "block")
	r.Audit = "BT"
	in := RoutingInput{Routes: []RoutingRule{r}}
	if _, err := e.svc.SetGlobalRouting(ctx, g0.Revision, in); err == nil {
		t.Fatal("没装配审计端口时应拒绝审计名")
	}

	d := testkit.DB(t)
	e.svc.UseAudit(accesssvc.New(accessrepo.New(d), tx.NewManager(d)))
	r2 := rule(`{"port":[6882]}`, "block")
	r2.Audit = "bt" // 不分大小写：与上一条共用一个编号，回显沿用先登记的写法
	in = RoutingInput{Routes: []RoutingRule{r, r2}}
	pub, err := e.svc.SetGlobalRouting(ctx, g0.Revision, in)
	if err != nil {
		t.Fatal(err)
	}
	g, err := e.svc.GetGlobalRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if g.Revision != pub.Revision || len(g.Routes) != 2 || g.Routes[0].Audit != "BT" || g.Routes[1].Audit != "BT" ||
		g.Routes[0].AuditID == 0 || g.Routes[0].AuditID != g.Routes[1].AuditID {
		t.Fatalf("回显不对：%+v", g.Routes)
	}
	// 下发路径（VisibleEnabledRoutes）也要读到编号，否则节点配置不带 routes[].audit。
	vis, err := e.svc.repo.VisibleEnabledRoutes(ctx, nil)
	if err != nil || len(vis) != 2 || vis[0].AuditID == nil || *vis[0].AuditID != g.Routes[0].AuditID {
		t.Fatalf("下发读不到审计编号：%+v err=%v", vis, err)
	}
	// 去掉审计名后编号清空，登记保留（日汇总还引用它）。
	plain := rule(`{"port":[6881]}`, "block")
	if _, err := e.svc.SetGlobalRouting(ctx, g.Revision, RoutingInput{Routes: []RoutingRule{plain}}); err != nil {
		t.Fatal(err)
	}
	var n int64
	if err := e.row(ctx, `SELECT count(*) FROM node_routes WHERE node_id IS NULL AND group_id IS NULL AND audit_id IS NOT NULL`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("去掉审计名后不该留编号：n=%d err=%v", n, err)
	}
}
