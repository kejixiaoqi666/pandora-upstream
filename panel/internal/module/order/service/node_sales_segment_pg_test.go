package service

// 删节点退款按履约时记下的真实付费段算（C2f，PR #79 补审阻塞 1）：后台改到期、赠送与付费续期交错时，
// 不能从购买单与授权现在的到期日重排付费段。

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	noderepo "github.com/aegispanel/aegis/internal/module/node/repo"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	usagerepo "github.com/aegispanel/aegis/internal/module/usage/repo"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 买月 10 元 → 后台把到期延长 3 个月 → 付 10 元续月：续的那段从延长后的到期日起算。
// 在真实续期开始前 1 小时删节点，第一张单早已用完，续的那段一天没用，应退 10。
func TestNodeSalesRefundExtendedThenRenewedPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "延长后续费")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	e.buyNode(t, ctx, u, f.month, "ext-1")
	extended := e.grantEndOf(t, ctx, f.node, u).AddDate(0, 3, 0)
	var grantID uuid.UUID
	if err := e.row(ctx, `SELECT id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, f.node, u).Scan(&grantID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.subs.UpdateNodeGrant(ctx, grantID, subsvc.NodeGrantPatch{ExpiresAt: &extended}); err != nil {
		t.Fatal(err)
	}
	e.buyNode(t, ctx, u, f.month, "ext-2")

	e.svc.now = func() time.Time { return extended.Add(-time.Hour) }
	p, err := e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	mustEq(t, "还没开始的付费续期全退", p.RefundTotal, dec("10"))
}

// 后台赠一个月 → 付 10 元续月（接在赠的那段后面）→ 后台再延长 3 个月：延长的是送的，不挪动已付的那段。
// 在付费段结束后 1 天删节点，付费段已用完，应退 0（只作废）。
func TestNodeSalesRefundGiftRenewThenExtendPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "赠送续费再延长")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	giftEnd := time.Now().AddDate(0, 1, 0)
	g, err := e.subs.CreateNodeGrant(ctx, subsvc.NodeGrantInput{NodeID: f.node, UserID: u, ExpiresAt: &giftEnd})
	if err != nil {
		t.Fatal(err)
	}
	e.buyNode(t, ctx, u, f.month, "gift-ext-1")
	paidEnd := e.grantEndOf(t, ctx, f.node, u)
	extended := paidEnd.AddDate(0, 3, 0)
	if _, err := e.subs.UpdateNodeGrant(ctx, g.ID, subsvc.NodeGrantPatch{ExpiresAt: &extended}); err != nil {
		t.Fatal(err)
	}

	e.svc.now = func() time.Time { return paidEnd.Add(24 * time.Hour) }
	p, err := e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	mustEq(t, "付费段已用完，后来送的时间不退", p.RefundTotal, dec("0"))
	if p.VoidOnly != 1 || len(p.Refunds) != 0 {
		t.Fatalf("应只作废 1 条、不退款：%+v", p)
	}
}

// 付费授权按分截断后退 0 元，也算「有效的付费授权」，挡住删服务器（第 86 项，PR #79 补审应改 2）：
// 0.01 元买一个月、商品已下架，两天后退款截成 0。修之前预检 Sold = false、删服务器把授权直接作废。
func TestServerDeleteBlockedByZeroCentPaidGrantPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "一分钱专线")
	e.mustExec(t, ctx, `UPDATE node_product_prices SET unit_amount = 0.01 WHERE id = ?`, f.month)
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	o := e.buyNode(t, ctx, u, f.month, "cent-1")
	if _, err := cat.ArchiveNodeProduct(ctx, f.product, 1); err != nil {
		t.Fatal(err)
	}
	e.svc.now = func() time.Time { return e.fulfilledAt(t, ctx, o.OrderID).Add(48 * time.Hour) }
	sales, err := e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	if !sales.RefundTotal.IsZero() || sales.PaidGrants != 1 {
		t.Fatalf("夹具应是退 0 元的有效付费授权：%+v", sales)
	}

	_, rdb := testkit.Redis(t)
	ns := nodesvc.New(noderepo.New(testkit.DB(t)), e.txm, e.svc.audit.(*auditsvc.Service), rdb)
	ns.UseNodeSales(raceSales{o: e.svc})
	ns.UseUsage(usagesvc.New(usagerepo.New(testkit.DB(t)), e.subs, nil))
	var server uuid.UUID
	if err := e.row(ctx, `SELECT server_id FROM nodes WHERE id = ?`, f.node).Scan(&server); err != nil {
		t.Fatal(err)
	}
	p, err := ns.PreviewServerDelete(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Nodes) != 1 || !p.Nodes[0].Sold {
		t.Fatalf("预检应把有效付费授权的节点标成还在卖：%+v", p.Nodes)
	}
	err = ns.DeleteServer(ctx, server, p.RowVersion)
	if ee := errs.As(err); ee == nil || ee.Code != errs.Conflict || ee.Fields["reason"] != "nodes_sold" {
		t.Fatalf("删服务器应 409 nodes_sold，得 %v", err)
	}
	if st := e.strCol(t, ctx, `SELECT status FROM node_grants WHERE node_id = ? AND user_id = ?`, f.node, u); st != subsvc.NodeGrantActive {
		t.Fatalf("挡住时授权不该动：%s", st)
	}
}

// 00199 的回填从订单与授权变更审计恢复存量单的付费段：用真 service 走出三种交错（延长后续费、赠送后续费再延长、连续续费）
// 与一种恢复不了的（新买那条审计没了），把履约时记下的段当标准答案，截出迁移文件里「回填开始 / 回填结束」之间的语句
// 写进临时表比对（审计时刻只到秒，起止差不到 1 秒）；恢复不了的没有行，退款走兼容口径，逐单不超过实付。
func TestNodePeriodsBackfillFromAuditPG(t *testing.T) {
	raw, err := os.ReadFile("../../../../db/migrations/00199_order_node_periods.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok1 := strings.Cut(string(raw), "-- 回填开始")
	backfill, _, ok2 := strings.Cut(rest, "-- 回填结束")
	if !ok1 || !ok2 || !strings.Contains(backfill, "INSERT INTO order_node_periods ") {
		t.Fatal("00199 里找不到回填开始、回填结束两行注释或回填的 INSERT")
	}
	backfill = strings.Replace(backfill, "INSERT INTO order_node_periods ", "INSERT INTO backfilled_periods ", 1)

	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "回填专线")
	ext, gift, chain, lost := e.mkUser(t, ctx), e.mkUser(t, ctx), e.mkUser(t, ctx), e.mkUser(t, ctx)
	for _, u := range []uuid.UUID{ext, gift, chain, lost} {
		e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	}
	grantOf := func(u uuid.UUID) uuid.UUID {
		var id uuid.UUID
		if err := e.row(ctx, `SELECT id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, f.node, u).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	extend := func(u uuid.UUID) {
		to := e.grantEndOf(t, ctx, f.node, u).AddDate(0, 3, 0)
		if _, err := e.subs.UpdateNodeGrant(ctx, grantOf(u), subsvc.NodeGrantPatch{ExpiresAt: &to}); err != nil {
			t.Fatal(err)
		}
	}
	var orders []uuid.UUID
	buy := func(u, price uuid.UUID, ref string) uuid.UUID {
		id := e.buyNode(t, ctx, u, price, ref).OrderID
		orders = append(orders, id)
		return id
	}
	buy(ext, f.month, "bf-ext-1")
	extend(ext)
	buy(ext, f.month, "bf-ext-2")
	giftEnd := time.Now().AddDate(0, 1, 0)
	if _, err := e.subs.CreateNodeGrant(ctx, subsvc.NodeGrantInput{NodeID: f.node, UserID: gift, ExpiresAt: &giftEnd}); err != nil {
		t.Fatal(err)
	}
	buy(gift, f.month, "bf-gift-1")
	extend(gift)
	buy(chain, f.month, "bf-chain-1")
	buy(chain, f.quarter, "bf-chain-2")
	lost1 := buy(lost, f.month, "bf-lost-1")
	lost2 := buy(lost, f.month, "bf-lost-2")

	type period struct {
		OrderID, GrantID uuid.UUID
		StartsAt, EndsAt time.Time
	}
	read := func(table string) map[uuid.UUID]period {
		var rows []period
		if err := testkit.DB(t).Conn(ctx).Raw(`SELECT order_id, grant_id, starts_at, ends_at FROM `+table+` WHERE order_id IN ?`, orders).Scan(&rows).Error; err != nil {
			t.Fatal(err)
		}
		out := map[uuid.UUID]period{}
		for _, r := range rows {
			out[r.OrderID] = r
		}
		return out
	}
	want := read("order_node_periods")
	if len(want) != len(orders) {
		t.Fatalf("履约应给每张单记一段，记了 %d 段", len(want))
	}
	// 新买那条审计丢了：新买的单与紧接着的续费都对不上，恢复不了
	var lostNo string
	if err := e.row(ctx, `SELECT order_no FROM orders WHERE id = ?`, lost1).Scan(&lostNo); err != nil {
		t.Fatal(err)
	}
	e.mustExec(t, ctx, `SET LOCAL session_replication_role = replica`)
	e.mustExec(t, ctx, `DELETE FROM audit_events WHERE action = 'node.grant_purchase' AND data->>'order_no' = ?`, lostNo)
	e.mustExec(t, ctx, `SET LOCAL session_replication_role = origin`)

	e.mustExec(t, ctx, `CREATE TEMP TABLE backfilled_periods (LIKE order_node_periods INCLUDING DEFAULTS) ON COMMIT DROP`)
	e.mustExec(t, ctx, backfill)
	got := read("backfilled_periods")
	for _, id := range orders {
		g, recovered := got[id]
		if id == lost1 || id == lost2 {
			if recovered {
				t.Fatalf("审计缺了的单不该恢复：%+v", g)
			}
			continue
		}
		w := want[id]
		if !recovered || g.GrantID != w.GrantID || w.StartsAt.Sub(g.StartsAt).Abs() >= time.Second || w.EndsAt.Sub(g.EndsAt).Abs() >= time.Second {
			t.Fatalf("单 %s 回填 %+v（恢复 %v），履约记的是 %+v", id, g, recovered, w)
		}
	}

	// 恢复不了的那位：去掉记下的段，整条授权走兼容口径（从第一张的履约时刻往后接），两张单都还没开始用，全退 20 元，不超过实付
	e.mustExec(t, ctx, `SET LOCAL session_replication_role = replica`)
	e.mustExec(t, ctx, `DELETE FROM order_node_periods WHERE order_id IN ?`, []uuid.UUID{lost1, lost2})
	e.mustExec(t, ctx, `SET LOCAL session_replication_role = origin`)
	e.svc.now = func() time.Time { return e.fulfilledAt(t, ctx, lost1).Add(time.Hour) }
	p, err := e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range p.Refunds {
		if r.UserID == lost {
			mustEq(t, "兼容口径", r.Amount, dec("20"))
			return
		}
	}
	t.Fatalf("恢复不了的那位应按兼容口径退款：%+v", p)
}
