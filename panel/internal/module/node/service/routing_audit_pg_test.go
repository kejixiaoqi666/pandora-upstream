package service

// 分流规则审计名：保存时经 access 登记成编号、读出补名字、配置文档带编号的 PostgreSQL 集成测试。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	accessrepo "github.com/aegispanel/aegis/internal/module/access/repo"
	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/aegispanel/aegis/internal/pkg/tx"
	"github.com/google/uuid"
)

func auditRule(matcher, out, audit string) RoutingRule {
	r := rule(matcher, out)
	r.Audit = audit
	return r
}

func TestRoutingAuditNamesPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	d := testkit.DB(t)
	e.svc.UseAudit(accesssvc.New(accessrepo.New(d), tx.NewManager(d)))
	srv := rtServer(t, ctx, e, "ready")
	node := rtNode(t, ctx, e, srv, "active", 20001)
	cdClearGlobal(t, ctx, e)

	g0, err := e.svc.GetGlobalRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 调用方带来的编号不算数：只认名字登记出来的
	forged := auditRule(`{"domain_suffix":["a.example"]}`, "block", "  测试审计  ")
	forged.AuditID = 999999
	forgedNoName := rule(`{"domain_suffix":["c.example"]}`, "direct")
	forgedNoName.AuditID = r0ID(t, e, ctx)
	pub, err := e.svc.SetGlobalRouting(ctx, g0.Revision, RoutingInput{Routes: []RoutingRule{
		forged,
		auditRule(`{"domain_suffix":["b.example"]}`, "block", "测试审计"),
		forgedNoName,
	}})
	if err != nil {
		t.Fatal(err)
	}
	g1, err := e.svc.GetGlobalRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if g1.Revision != pub.Revision {
		t.Fatalf("读出的 revision %q 与保存返回的 %q 不一致", g1.Revision, pub.Revision)
	}
	r := g1.Routes
	if len(r) != 3 || r[0].Audit != "测试审计" || r[0].AuditID <= 0 || r[0].AuditID == 999999 {
		t.Fatalf("第 1 条应登记成新编号并去掉首尾空白：%+v", r)
	}
	if r[1].AuditID != r[0].AuditID || r[2].AuditID != 0 || r[2].Audit != "" {
		t.Fatalf("同名共用编号、不带审计名的为 0：%+v", r)
	}

	// 不分大小写沿用原编号、原名字；改审计名改 revision
	g2, err := e.svc.SetGlobalRouting(ctx, g1.Revision, RoutingInput{Routes: []RoutingRule{
		auditRule(`{"domain_suffix":["a.example"]}`, "block", "BT-Probe"),
		auditRule(`{"domain_suffix":["b.example"]}`, "block", "bt-probe"),
		rule(`{"domain_suffix":["c.example"]}`, "direct"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if g2.Revision == g1.Revision {
		t.Fatal("改了审计名，revision 应变")
	}
	g3, err := e.svc.GetGlobalRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if g3.Routes[0].AuditID != g3.Routes[1].AuditID || g3.Routes[1].Audit != "BT-Probe" || g3.Routes[0].AuditID == r[0].AuditID {
		t.Fatalf("大小写不同应是同一个审计名、沿用先登记的写法：%+v", g3.Routes)
	}

	// 配置文档 routes[].audit 带编号，没审计名的不带这个键；预览补名字
	docs, err := e.svc.ServerConfigs(ctx, []uuid.UUID{srv})
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Routes []map[string]any `json:"routes"`
	}
	if err := json.Unmarshal(cdFindDoc(docs[srv], node).JSON, &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Routes) != 3 || body.Routes[0]["audit"] != float64(g3.Routes[0].AuditID) {
		t.Fatalf("文档 routes 应带审计编号：%v", body.Routes)
	}
	if _, has := body.Routes[2]["audit"]; has {
		t.Fatalf("不审计的规则不该带 audit 键（旧版节点端照样认，但文档要与没有审计时逐字节一样）：%v", body.Routes[2])
	}
	prev, err := e.svc.PreviewNodeRouting(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	if prev.Routes[0].Audit != "BT-Probe" || prev.Routes[0].AuditID != g3.Routes[0].AuditID {
		t.Fatalf("预览应补审计名：%+v", prev.Routes[0])
	}

	// 节点私有与路由组同样登记
	ver := rtNodeVersion(t, ctx, e, node)
	if _, err := e.svc.SetNodeRouting(ctx, node, ver, RoutingInput{Routes: []RoutingRule{
		auditRule(`{"port":[25]}`, "block", "smtp"),
	}}); err != nil {
		t.Fatal(err)
	}
	nr, err := e.svc.GetNodeRouting(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	if len(nr.Routes) != 1 || nr.Routes[0].Audit != "smtp" || nr.Routes[0].AuditID <= 0 {
		t.Fatalf("节点私有规则应带审计名：%+v", nr.Routes)
	}
	grp := rtGroup(t, ctx, e, "审计组", 0)
	gr, err := e.svc.GetGroupRouting(ctx, grp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.SetGroupRouting(ctx, grp.ID, gr.RowVersion, RoutingInput{Routes: []RoutingRule{
		auditRule(`{"port":[465]}`, "block", "SMTP"),
	}}); err != nil {
		t.Fatal(err)
	}
	if gr, err = e.svc.GetGroupRouting(ctx, grp.ID); err != nil {
		t.Fatal(err)
	}
	if len(gr.Routes) != 1 || gr.Routes[0].Audit != "smtp" || gr.Routes[0].AuditID != nr.Routes[0].AuditID {
		t.Fatalf("路由组规则应登记审计名（不分大小写沿用节点私有登记的 smtp）：%+v", gr.Routes)
	}

	// 超长与控制字符回 422，不登记
	for _, bad := range []string{strings.Repeat("审", accesssvc.MaxAuditNameLen+1), "a\x01b"} {
		_, err := e.svc.SetGlobalRouting(ctx, g2.Revision, RoutingInput{Routes: []RoutingRule{
			auditRule(`{"port":[25]}`, "block", bad),
		}})
		var ee *errs.Error
		if !errors.As(err, &ee) || ee.Code != errs.ValidationFailed {
			t.Fatalf("审计名 %q 应 422，得 %v", bad, err)
		}
	}
}

// 没装审计端口（旧装配）时：不带审计名照常保存，带了回 422，不会把名字静默丢掉。
func TestRoutingAuditWithoutPortPG(t *testing.T) {
	e, ctx := newInvEnv(t)
	cdClearGlobal(t, ctx, e)
	g, err := e.svc.GetGlobalRouting(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.SetGlobalRouting(ctx, g.Revision, RoutingInput{Routes: []RoutingRule{
		auditRule(`{"port":[25]}`, "block", "smtp"),
	}})
	var ee *errs.Error
	if !errors.As(err, &ee) || ee.Code != errs.ValidationFailed {
		t.Fatalf("没装审计端口时带审计名应 422，得 %v", err)
	}
	if _, err := e.svc.SetGlobalRouting(ctx, g.Revision, RoutingInput{Routes: []RoutingRule{
		rule(`{"port":[25]}`, "block"),
	}}); err != nil {
		t.Fatal(err)
	}
}

// r0ID 先登记一个真实存在的审计编号，用来伪造「没有审计名却带编号」的规则（外键在，伪造的编号能写进去才看得出漏清）。
func r0ID(t *testing.T, e *invEnv, ctx context.Context) int64 {
	t.Helper()
	var id int64
	if err := e.row(ctx, `INSERT INTO audit_names (name) VALUES ('伪造用') RETURNING id`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}
