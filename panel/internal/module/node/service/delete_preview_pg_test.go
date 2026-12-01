package service

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// fakeSales 记下删除时收到的退款合计；合计不是 want 就回 409（真实现由 order 重算，见 order 的 TestNodeSalesRefundPG）。
type fakeSales struct {
	impact NodeSalesImpact
	// byNode 非空时按节点给预检结果（删服务器时逐个节点判）
	byNode   map[uuid.UUID]NodeSalesImpact
	gotNames []string
}

func (f *fakeSales) PreviewNodeSales(_ context.Context, id uuid.UUID) (NodeSalesImpact, error) {
	if f.byNode != nil {
		return f.byNode[id], nil
	}
	return f.impact, nil
}

func (f *fakeSales) WindDownNodeSales(ctx context.Context, id uuid.UUID, name string, expected decimal.Decimal) (NodeSalesImpact, error) {
	want, _ := f.PreviewNodeSales(ctx, id)
	if !expected.Equal(want.RefundTotal) {
		return NodeSalesImpact{}, errs.Newf(errs.Conflict, "退款金额变了")
	}
	f.gotNames = append(f.gotNames, name)
	return f.impact, nil
}

// TestNodeDeletePreviewPG：预检列出的风险与删掉之后的实际一致——只空掉绑着套餐的组、断掉做入口与落地的链；
// 退款合计带错时删不掉，带对了删掉；服务器预检分清会下线与会解绑的节点。
func TestNodeDeletePreviewPG(t *testing.T) {
	e, cat, ctx := newInvListEnv(t)
	sales := &fakeSales{impact: NodeSalesImpact{ActiveProducts: []string{"专线商品"}, RefundUsers: 2, RefundTotal: decimal.RequireFromString("12.34"), VoidOnlyUsers: 1}}
	e.svc.UseNodeSales(sales)

	_, a := invActiveNode(t, e, ctx, "dp-a", "a", 24001)
	srvB, b := invActiveNode(t, e, ctx, "dp-b", "b", 24002)
	draft := e.ssNode(t, ctx, srvB.ID, "draft", 24003)

	solo, shared, noPlan := e.pool(t, ctx, "active"), e.pool(t, ctx, "active"), e.pool(t, ctx, "active")
	cat.plans[solo] = []string{"月付套餐"}
	cat.unbound[noPlan] = true
	for _, m := range [][2]uuid.UUID{{a.ID, solo}, {a.ID, shared}, {a.ID, noPlan}, {b.ID, shared}} {
		if err := e.exec(ctx, `INSERT INTO node_pool_members (node_id, pool_id) VALUES (?, ?)`, m[0], m[1]); err != nil {
			t.Fatal(err)
		}
	}
	var entryGroup, landingGroup uuid.UUID
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`, e.name("cg-entry"), a.ID).Scan(&entryGroup); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO chain_groups (name, entry_node_id) VALUES (?, ?) RETURNING id`, e.name("cg-land"), b.ID).Scan(&landingGroup); err != nil {
		t.Fatal(err)
	}
	if err := e.exec(ctx, `INSERT INTO chain_members (group_id, code, landing_node_id) VALUES (?, 1, ?)`, landingGroup, a.ID); err != nil {
		t.Fatal(err)
	}

	p, err := e.svc.PreviewNodeDelete(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.EmptiedPools) != 1 || p.EmptiedPools[0].ID != solo || len(p.EmptiedPools[0].Plans) != 1 || p.EmptiedPools[0].Plans[0] != "月付套餐" {
		t.Fatalf("会空的组只该是绑了套餐、没有别的在役节点的那个：%+v", p.EmptiedPools)
	}
	roles := map[uuid.UUID]string{}
	for _, c := range p.BrokenChains {
		roles[c.GroupID] = c.Role
	}
	if len(roles) != 2 || roles[entryGroup] != "entry" || roles[landingGroup] != "landing" {
		t.Fatalf("会断的链 %+v", p.BrokenChains)
	}
	if p.RefundUsers != 2 || !p.RefundTotal.Equal(decimal.RequireFromString("12.34")) || p.VoidOnlyUsers != 1 || p.RowVersion != a.RowVersion || p.OnlineUsers != 0 {
		t.Fatalf("预检 %+v", p)
	}

	// 退款合计对不上：删不掉，节点照旧在役
	err = e.svc.DeleteNode(ctx, a.ID, a.RowVersion, "", decimal.RequireFromString("12.33"))
	_ = invWantCode(t, err, errs.Conflict)
	if st, _ := invServingOf(t, e, ctx, a.ID); st != NodeActive {
		t.Fatalf("对不上时节点不该动：%s", st)
	}
	if err := e.svc.DeleteNode(ctx, a.ID, a.RowVersion, "机房到期", p.RefundTotal); err != nil {
		t.Fatal(err)
	}
	if len(sales.gotNames) != 1 || sales.gotNames[0] != a.Name {
		t.Fatalf("收尾收到的节点名 %v", sales.gotNames)
	}
	// 实际：落地是它的链式成员留在组里、没有链路（断了）；shared 组现在只剩 b，b 的预检里它会空
	if n := invScalar[int64](t, e, ctx, `SELECT count(*) FROM chain_members WHERE landing_node_id = ? AND link_node_id IS NOT NULL`, a.ID); n != 0 {
		t.Fatalf("落地是删掉节点的链式成员不该还有链路，还剩 %d", n)
	}
	pb, err := e.svc.PreviewNodeDelete(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(pb.EmptiedPools) != 1 || pb.EmptiedPools[0].ID != shared {
		t.Fatalf("删掉 a 之后 b 是 shared 组最后一个在役节点：%+v", pb.EmptiedPools)
	}
	_, err = e.svc.PreviewNodeDelete(ctx, a.ID)
	_ = invWantCode(t, err, errs.NotFound)

	sp, err := e.svc.PreviewServerDelete(ctx, srvB.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]string{}
	for _, n := range sp.Nodes {
		got[n.ID] = n.Action
		if n.Protocol != "shadowsocks" {
			t.Fatalf("协议 %q", n.Protocol)
		}
	}
	if len(got) != 2 || got[b.ID] != ServerDeleteRetire || got[draft.ID] != ServerDeleteUnbind {
		t.Fatalf("服务器预检 %+v", sp.Nodes)
	}

	// 名下节点还在单独卖（b 有在售商品、草稿节点有要退款的付费授权）：预检标出、删服务器 409 列出节点名，服务器和节点都不动
	// 已停用的节点也算（只解绑、留作配置的节点上的付费授权与在售商品同样挡删服务器）
	disabled := e.ssNode(t, ctx, srvB.ID, "disabled", 24004)
	if err := e.exec(ctx, `UPDATE nodes SET serving_status = 'disabled' WHERE id = ?`, disabled.ID); err != nil {
		t.Fatal(err)
	}
	if st, _ := invServingOf(t, e, ctx, disabled.ID); st != NodeDisabled {
		t.Fatalf("夹具该是已停用：%s", st)
	}
	sales.byNode = map[uuid.UUID]NodeSalesImpact{
		b.ID:        {ActiveProducts: []string{"b 专线"}},
		draft.ID:    {RefundUsers: 1, RefundTotal: decimal.RequireFromString("1.00")},
		disabled.ID: {ActiveProducts: []string{"停用专线"}},
	}
	sp, err = e.svc.PreviewServerDelete(ctx, srvB.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range sp.Nodes {
		if !n.Sold {
			t.Fatalf("还在卖的节点预检该标 sold：%+v", sp.Nodes)
		}
	}
	err = e.svc.DeleteServer(ctx, srvB.ID, sp.RowVersion)
	ee := invWantCode(t, err, errs.Conflict)
	if ee.Fields["reason"] != "nodes_sold" || !strings.Contains(ee.Fields["nodes"], b.Name) || !strings.Contains(ee.Fields["nodes"], draft.Name) ||
		!strings.Contains(ee.Fields["nodes"], disabled.Name) {
		t.Fatalf("删服务器该列出还在卖的节点：%+v", ee)
	}
	if st, _ := invServingOf(t, e, ctx, b.ID); st != NodeActive {
		t.Fatalf("挡住时节点不该动：%s", st)
	}
	// 只作废、不退款的（后台送的）不挡：节点逐个删掉商品与付费授权之后，服务器能删；
	// 会退役的 b 照删节点收尾（作废授权、退款 0），只解绑的草稿节点不动
	sales.byNode = map[uuid.UUID]NodeSalesImpact{b.ID: {VoidOnlyUsers: 3}}
	sales.gotNames = nil
	if err := e.svc.DeleteServer(ctx, srvB.ID, sp.RowVersion); err != nil {
		t.Fatal(err)
	}
	if len(sales.gotNames) != 1 || sales.gotNames[0] != b.Name {
		t.Fatalf("删服务器只该收尾会退役的节点，收尾了 %v", sales.gotNames)
	}
	if st, _ := invServingOf(t, e, ctx, b.ID); st != NodeRetired {
		t.Fatalf("删服务器后在役节点该退役：%s", st)
	}
}
