package service

// 删节点退款按履约时记下的真实付费段算（C2f，PR #79 补审阻塞 1）：后台改到期、赠送与付费续期交错时，
// 不能从购买单与授权现在的到期日重排付费段。

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	noderepo "github.com/aegispanel/aegis/internal/module/node/repo"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	usagerepo "github.com/aegispanel/aegis/internal/module/usage/repo"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/money"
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

	ns, server := e.serverDeleter(t, ctx, f.node)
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

// 授权上只有没记段的单（C2f 第二轮审查应改 5）：有没有付费授权按估出的段算，和记了段的同一个判断（spansRefund 的「还没用完」）。
// 0.01 元的月单没记段、商品已下架，两天后退款截成 0：仍是有效的付费授权，删服务器 409 nodes_sold。
func TestServerDeleteUnrecordedPaidGrantPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "没记段一分钱")
	e.mustExec(t, ctx, `UPDATE node_product_prices SET unit_amount = 0.01 WHERE id = ?`, f.month)
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	o := e.buyNode(t, ctx, u, f.month, "legacy-cent").OrderID
	e.dropPeriods(t, ctx, o)
	if _, err := cat.ArchiveNodeProduct(ctx, f.product, 1); err != nil {
		t.Fatal(err)
	}
	paid := e.fulfilledAt(t, ctx, o)
	e.svc.now = func() time.Time { return paid.Add(48 * time.Hour) }
	if _, p := e.refundOf(t, ctx, f.node, u); !p.RefundTotal.IsZero() || p.PaidGrants != 1 {
		t.Fatalf("没记段、退 0 元的付费授权应算有效的付费授权：%+v", p)
	}
	ns, server := e.serverDeleter(t, ctx, f.node)
	p, err := ns.PreviewServerDelete(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	err = ns.DeleteServer(ctx, server, p.RowVersion)
	if ee := errs.As(err); ee == nil || ee.Code != errs.Conflict || ee.Fields["reason"] != "nodes_sold" {
		t.Fatalf("删服务器应 409 nodes_sold，得 %v", err)
	}
}

// mustServerDeleteSold 下架 f 的商品后删 f 节点所在的服务器，断言 409 nodes_sold（还有有效的付费授权，第 86 项）。
func (e *env) mustServerDeleteSold(t *testing.T, ctx context.Context, cat *catalogsvc.Service, f nodeSaleFixture) {
	t.Helper()
	if _, err := cat.ArchiveNodeProduct(ctx, f.product, 1); err != nil {
		t.Fatal(err)
	}
	ns, server := e.serverDeleter(t, ctx, f.node)
	p, err := ns.PreviewServerDelete(ctx, server)
	if err != nil {
		t.Fatal(err)
	}
	err = ns.DeleteServer(ctx, server, p.RowVersion)
	if ee := errs.As(err); ee == nil || ee.Code != errs.Conflict || ee.Fields["reason"] != "nodes_sold" {
		t.Fatalf("删服务器应 409 nodes_sold，得 %v", err)
	}
}

// setMonthPrice 把月价改成 amount（下一张月单按它付）。
func (e *env) setMonthPrice(t *testing.T, ctx context.Context, f nodeSaleFixture, amount string) {
	t.Helper()
	e.mustExec(t, ctx, `UPDATE node_product_prices SET unit_amount = ? WHERE id = ?`, dec(amount), f.month)
}

// 估出的段不截别的段（C2f 第三轮审查阻塞 1）：没记段的单估出的位置可能是错的，不能拿它去截记了段的真实付费段。
// 估法：订单开的授权往后接，每张没记段的单从前一段（记没记段都算）的终点接上；后台送的授权往前排，锚在第一张没记段的单之后、
// 最早一段记了段的起点（没有就是授权到期）。三个反例都还没用完，按真实发生的应全退；修之前被估出的段截掉。
func TestNodeSalesEstimateDoesNotCutRecordedPG(t *testing.T) {
	cases := []struct {
		name string
		run  func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) (now time.Time, want decimal.Decimal)
	}{
		// GPT：月 10（没记段）→ 后台延长 4 个月 → 月 37（记了段，从延长后的到期起）→ 再延长到 8 个月 → 月 91（没记段）。
		// 在 37 那段开始前 1 小时删：37 一天没用、91 实际在最后也没开始，应退 128；修之前 91 估在第一张之后、截空了 37，退 0。
		{"延长后买记段再延长买没记段", func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) (time.Time, decimal.Decimal) {
			o1 := e.buyNode(t, ctx, u, f.month, "gpt-1").OrderID
			start := e.fulfilledAt(t, ctx, o1)
			e.setGrantEnd(t, ctx, f.node, u, start.AddDate(0, 4, 0))
			e.setMonthPrice(t, ctx, f, "37")
			e.buyNode(t, ctx, u, f.month, "gpt-2")
			e.setGrantEnd(t, ctx, f.node, u, start.AddDate(0, 8, 0))
			e.setMonthPrice(t, ctx, f, "91")
			o3 := e.buyNode(t, ctx, u, f.month, "gpt-3").OrderID
			e.dropPeriods(t, ctx, o1, o3)
			return start.AddDate(0, 4, 0).Add(-time.Hour), dec("128")
		}},
		// Opus P1：月 A 10（记了段）→ 续月 B 10（没记段）→ B 付款后 1 小时删：两段都没开始用，应退 20；修之前 B 估在付款时刻、截空了 A，退 10。
		{"记段之后续没记段", func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) (time.Time, decimal.Decimal) {
			e.buyNode(t, ctx, u, f.month, "p1-1")
			b := e.buyNode(t, ctx, u, f.month, "p1-2").OrderID
			e.dropPeriods(t, ctx, b)
			return e.fulfilledAt(t, ctx, b).Add(time.Hour), dec("20")
		}},
		// Opus P2：后台送一个月 → 买 A 10（没记段）→ 买 B 10（记了段）：都还没开始用，应退 20；修之前 A 从授权到期往前排、与 B 重叠，退 10.96。
		{"送之后没记段再记段", func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) (time.Time, decimal.Decimal) {
			giftEnd := time.Now().AddDate(0, 1, 0)
			if _, err := e.subs.CreateNodeGrant(ctx, subsvc.NodeGrantInput{NodeID: f.node, UserID: u, ExpiresAt: &giftEnd}); err != nil {
				t.Fatal(err)
			}
			a := e.buyNode(t, ctx, u, f.month, "p2-1").OrderID
			b := e.buyNode(t, ctx, u, f.month, "p2-2").OrderID
			e.dropPeriods(t, ctx, a)
			return e.fulfilledAt(t, ctx, b).Add(time.Hour), dec("20")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, ctx := newEnv(t)
			cat := nodeShopEnv(t, e)
			e.mkPayProvider(t, ctx, "epay-ns")
			f := mkNodeSale(t, e, ctx, cat, "估算不截"+c.name)
			u := e.mkUser(t, ctx)
			e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
			now, want := c.run(t, e, ctx, f, u)
			e.svc.now = func() time.Time { return now }
			got, p := e.refundOf(t, ctx, f.node, u)
			mustEq(t, c.name, got, want)
			if p.PaidGrants != 1 {
				t.Fatalf("还有没用完的付费段，应算有效的付费授权：%+v", p)
			}
			e.mustServerDeleteSold(t, ctx, cat, f)
		})
	}
}

// 没记段、实付为正的单，估出的段终点在授权现在的到期之前，仍算有效的付费授权（C2f 第三轮审查应改 2，协调线程定保守挡）：
// 估出的位置可能是错的，到期之前那段时间分不清是送的还是付费的。Opus P4：月 A（没记段）→ 后台延长 3 个月 → 续月 B（没记段，
// 估在 A 之后）→ 在估出的 B 段用完后 1 天删：退 0，但 PaidGrants = 1、删服务器 409。修之前估出的段用完就不算，删服务器被放行。
func TestServerDeleteUnrecordedUsedUpEstimatePG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "估出的段用完")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	a := e.buyNode(t, ctx, u, f.month, "p4-1").OrderID
	start := e.fulfilledAt(t, ctx, a)
	e.setGrantEnd(t, ctx, f.node, u, e.grantEndOf(t, ctx, f.node, u).AddDate(0, 3, 0))
	b := e.buyNode(t, ctx, u, f.month, "p4-2").OrderID
	e.dropPeriods(t, ctx, a, b)
	// 估法：A 从履约时刻起一个月，B 从 A 的终点接一个月
	aEnd := subsvc.PeriodEndFor(start, subsvc.PriceSnapshot{Interval: "month", IntervalCount: 1})
	bEnd := subsvc.PeriodEndFor(aEnd, subsvc.PriceSnapshot{Interval: "month", IntervalCount: 1})
	e.svc.now = func() time.Time { return bEnd.Add(24 * time.Hour) }
	got, p := e.refundOf(t, ctx, f.node, u)
	mustEq(t, "估出的段都用完了", got, dec("0"))
	if p.PaidGrants != 1 {
		t.Fatalf("估出的段终点在授权到期之前，应保守算作有效的付费授权：%+v", p)
	}
	e.mustServerDeleteSold(t, ctx, cat, f)
}

// serverDeleter 是能删 node 所在服务器的 node service（节点收尾经 raceSales 调这个 env 的 order service）与那台服务器。
func (e *env) serverDeleter(t *testing.T, ctx context.Context, node uuid.UUID) (*nodesvc.Service, uuid.UUID) {
	t.Helper()
	_, rdb := testkit.Redis(t)
	ns := nodesvc.New(noderepo.New(testkit.DB(t)), e.txm, e.svc.audit.(*auditsvc.Service), rdb)
	ns.UseNodeSales(raceSales{o: e.svc})
	ns.UseUsage(usagesvc.New(usagerepo.New(testkit.DB(t)), e.subs, nil))
	var server uuid.UUID
	if err := e.row(ctx, `SELECT server_id FROM nodes WHERE id = ?`, node).Scan(&server); err != nil {
		t.Fatal(err)
	}
	return ns, server
}

// backfillSQL 截出 00199 里「回填开始 / 回填结束」之间的语句，改成写进临时表 backfilled_periods。
func backfillSQL(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile("../../../../db/migrations/00199_order_node_periods.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok1 := strings.Cut(string(raw), "-- 回填开始")
	backfill, _, ok2 := strings.Cut(rest, "-- 回填结束")
	if !ok1 || !ok2 || !strings.Contains(backfill, "INSERT INTO order_node_periods ") {
		t.Fatal("00199 里找不到回填开始、回填结束两行注释或回填的 INSERT")
	}
	return strings.Replace(backfill, "INSERT INTO order_node_periods ", "INSERT INTO backfilled_periods ", 1)
}

// 00199 的回填从订单与授权变更审计恢复存量单的付费段：用真 service 走出三种交错（延长后续费、赠送后续费再延长、连续续费）
// 与一种恢复不了的（新买那条审计没了），把履约时记下的段当标准答案，截出迁移文件里「回填开始 / 回填结束」之间的语句
// 写进临时表比对（审计时刻只到秒，起止差不到 1 秒）；恢复不了的没有行，退款走兼容口径，逐单不超过实付。
func TestNodePeriodsBackfillFromAuditPG(t *testing.T) {
	backfill := backfillSQL(t)
	e, ctx := newEnv(t)
	// 回填按审计 id 排先后，靠的是 id 由库在插入时生成（插入在拿到授权行锁之后）；audit 的 Go 模型不填 id
	if d := e.strCol(t, ctx, `SELECT column_default FROM information_schema.columns WHERE table_name = 'audit_events' AND column_name = 'id'`); d != "uuidv7()" {
		t.Fatalf("audit_events.id 的缺省是 %q，回填按 id 排先后的前提不成立", d)
	}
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
	exact := map[uuid.UUID]bool{}
	exact[buy(ext, f.month, "bf-ext-1")] = true
	extend(ext)
	exact[buy(ext, f.month, "bf-ext-2")] = true
	giftEnd := time.Now().AddDate(0, 1, 0)
	if _, err := e.subs.CreateNodeGrant(ctx, subsvc.NodeGrantInput{NodeID: f.node, UserID: gift, ExpiresAt: &giftEnd}); err != nil {
		t.Fatal(err)
	}
	buy(gift, f.month, "bf-gift-1")
	extend(gift)
	exact[buy(chain, f.month, "bf-chain-1")] = true
	exact[buy(chain, f.quarter, "bf-chain-2")] = true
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
		if !recovered || g.GrantID != w.GrantID {
			t.Fatalf("单 %s 回填 %+v（恢复 %v），履约记的是 %+v", id, g, recovered, w)
		}
		// 秒以下恢复得出来的（新买的单与接在它后面的续费、接在授权现在到期上的续费）逐微秒相同；
		// 接在后台改过的到期上、又不是最后一次改的（赠送那位），只能偏向用户：不早于真实值、晚不到 1 秒
		if exact[id] {
			if !g.StartsAt.Equal(w.StartsAt) || !g.EndsAt.Equal(w.EndsAt) {
				t.Fatalf("单 %s 应逐微秒恢复：回填 %+v，履约记的是 %+v", id, g, w)
			}
		} else if d := g.EndsAt.Sub(w.EndsAt); d < 0 || d >= time.Second || g.StartsAt.Before(w.StartsAt) {
			t.Fatalf("单 %s 应偏向用户（不早于、晚不到 1 秒）：回填 %+v，履约记的是 %+v", id, g, w)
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

// grantID 是 user 在 node 上那条有效授权。
func (e *env) grantID(t *testing.T, ctx context.Context, node, user uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := e.row(ctx, `SELECT id FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, node, user).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// setGrantEnd 以后台修改的方式把授权到期改成 to（延长或改短）。
func (e *env) setGrantEnd(t *testing.T, ctx context.Context, node, user uuid.UUID, to time.Time) {
	t.Helper()
	if _, err := e.subs.UpdateNodeGrant(ctx, e.grantID(t, ctx, node, user), subsvc.NodeGrantPatch{ExpiresAt: &to}); err != nil {
		t.Fatal(err)
	}
}

// dropPeriods 删掉这些单记下的段，模拟 00199 之前履约、回填恢复不了的存量单。
func (e *env) dropPeriods(t *testing.T, ctx context.Context, orders ...uuid.UUID) {
	t.Helper()
	e.mustExec(t, ctx, `SET LOCAL session_replication_role = replica`)
	e.mustExec(t, ctx, `DELETE FROM order_node_periods WHERE order_id IN ?`, orders)
	e.mustExec(t, ctx, `SET LOCAL session_replication_role = origin`)
}

func (e *env) refundOf(t *testing.T, ctx context.Context, node, user uuid.UUID) (decimal.Decimal, NodeSales) {
	t.Helper()
	p, err := e.svc.PreviewNodeSales(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range p.Refunds {
		if r.UserID == user {
			return r.Amount, p
		}
	}
	return decimal.Zero, p
}

// spanDays 是 [start, end) 按天四舍五入的天数（与退款的分母同口径，独立算一遍）。
func spanDays(start, end time.Time) int64 {
	return int64((end.Sub(start) + 12*time.Hour) / (24 * time.Hour))
}

// 新旧混在一起（C2f 审查阻塞 1）：旧月单没记段 → 后台延长 3 个月 → 付 10 元续月（记了段）。在续的那段开始前 1 小时删：
// 记了段的单照记下的段算，不因为旧单缺记录被推翻，应退 10；授权上有没记段的已付款单，算有效的付费授权。
// 修之前整条授权退回旧算法，续的那段被排到旧单后面、已用完，退 0，PaidGrants 也是 0、删服务器被放行。
func TestNodeSalesRefundLegacyThenRecordedPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "混合续费")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	old := e.buyNode(t, ctx, u, f.month, "mix-1").OrderID
	e.dropPeriods(t, ctx, old)
	extended := e.grantEndOf(t, ctx, f.node, u).AddDate(0, 3, 0)
	e.setGrantEnd(t, ctx, f.node, u, extended)
	e.buyNode(t, ctx, u, f.month, "mix-2")

	e.svc.now = func() time.Time { return extended.Add(-time.Hour) }
	got, p := e.refundOf(t, ctx, f.node, u)
	mustEq(t, "记了段的续费全退，旧单已用完", got, dec("10"))
	if p.PaidGrants != 1 {
		t.Fatalf("有没记段的已付款单，应算有效的付费授权：%+v", p)
	}
}

// 旧单没记段、新单记了段：旧月单 → 后台改短到 10 天后 → 续月（记了段，从改短后的到期日起）。第 5 天删：
// 旧单按旧算法估成从履约时刻起的一个月，再和记了段的单按购买先后一起截（C2f 第二轮审查阻塞 2）：截到续的那段的起点，
// 剩 5 天，退 10 × 5 ÷ d1；续的那段一天没用，全退 10，合计 11.61（d1 = 31）。
// 上一轮的期望 18.38 是错的：估出的段不截，按一个月剩 d1 − 5 天退，把后台改短拿走、又被续费重新买下的那几天退了两次。
func TestNodeSalesRefundLegacyEstimatePlusRecordedPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "旧估新记")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	old := e.buyNode(t, ctx, u, f.month, "est-1").OrderID
	start := e.fulfilledAt(t, ctx, old)
	d1 := spanDays(start, e.grantEndOf(t, ctx, f.node, u))
	e.dropPeriods(t, ctx, old)
	e.setGrantEnd(t, ctx, f.node, u, start.Add(10*24*time.Hour))
	e.buyNode(t, ctx, u, f.month, "est-2")

	e.svc.now = func() time.Time { return start.Add(5*24*time.Hour + time.Hour) }
	got, _ := e.refundOf(t, ctx, f.node, u)
	mustEq(t, "新单的段 + 旧单截到新段起点的估算", got, money.MulRatio(dec("10"), 5, d1).Add(dec("10")))
}

// 后台把付费授权改短后用户再续费，两段重叠（C2f 审查阻塞 2）：买月 10 元 → 后台改短到付款后 2 天 → 再付 10 元续月（从改短后的到期起）。
// 付款后 1 小时删：第一段截到第二段的起点、还剩 2 天，退 10 × 2 ÷ d1；第二段全退 10。修之前第一段按自己的终点算、全退，合计 20。
func TestNodeSalesRefundShortenThenRenewPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "改短后续费")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	first := e.buyNode(t, ctx, u, f.month, "short-1").OrderID
	start := e.fulfilledAt(t, ctx, first)
	d1 := spanDays(start, e.grantEndOf(t, ctx, f.node, u))
	e.setGrantEnd(t, ctx, f.node, u, start.Add(2*24*time.Hour))
	second := e.buyNode(t, ctx, u, f.month, "short-2").OrderID

	e.svc.now = func() time.Time { return e.fulfilledAt(t, ctx, second).Add(time.Hour) }
	got, _ := e.refundOf(t, ctx, f.node, u)
	mustEq(t, "改短后续费", got, money.MulRatio(dec("10"), 2, d1).Add(dec("10")))
}

// 改短拿走的段排在后买的段之后（C2f 第二轮审查阻塞 1）：月 A 10 元 → 第二张单续上 → 后台改短到 A 付款后 2 天 → 第三张单从改短后的到期起，
// 第三张单付款后 1 小时删。按购买先后截：A 截到第三段的起点、剩 2 天，退 10 × 2 ÷ d1；第二段整段在改短之后，被第三段截空，退 0；
// 第三段一天没用，全退。修之前按起点排，第二段（起点最晚）排在第三段之后，反过来截了第三段、自己按授权到期退。
func TestNodeSalesRefundCutInPurchaseOrderPG(t *testing.T) {
	cases := []struct {
		name          string
		second, third func(nodeSaleFixture) uuid.UUID
		thirdPaid     string
		extend        bool // 删之前后台再把到期延长 6 个月
	}{
		// GPT：月 → 提前续季 → 改短 → 再买月：应退 10.64，修之前 15.99 那一类
		{"月续季改短再买月", quarterPrice, monthPrice, "10", false},
		// Opus：月 → 续季 → 改短 → 续月 → 后台延长 6 个月：应退 10.64，修之前把整个季度也退了（36.99 那一类）
		{"月续季改短续月再延长", quarterPrice, monthPrice, "10", true},
		// Opus：月 → 续月 → 改短 → 续季：应退 27.64，修之前季度被第二段截掉一大块（19.34 那一类）
		{"月续月改短续季", monthPrice, quarterPrice, "27", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e, ctx := newEnv(t)
			cat := nodeShopEnv(t, e)
			e.mkPayProvider(t, ctx, "epay-ns")
			f := mkNodeSale(t, e, ctx, cat, "购买先后"+c.name)
			u := e.mkUser(t, ctx)
			e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
			first := e.buyNode(t, ctx, u, f.month, "ord-1").OrderID
			start := e.fulfilledAt(t, ctx, first)
			d1 := spanDays(start, e.grantEndOf(t, ctx, f.node, u))
			e.buyNode(t, ctx, u, c.second(f), "ord-2")
			e.setGrantEnd(t, ctx, f.node, u, start.Add(2*24*time.Hour))
			third := e.buyNode(t, ctx, u, c.third(f), "ord-3").OrderID
			if c.extend {
				e.setGrantEnd(t, ctx, f.node, u, e.grantEndOf(t, ctx, f.node, u).AddDate(0, 6, 0))
			}

			e.svc.now = func() time.Time { return e.fulfilledAt(t, ctx, third).Add(time.Hour) }
			got, _ := e.refundOf(t, ctx, f.node, u)
			mustEq(t, c.name, got, money.MulRatio(dec("10"), 2, d1).Add(dec(c.thirdPaid)))
		})
	}
}

func monthPrice(f nodeSaleFixture) uuid.UUID   { return f.month }
func quarterPrice(f nodeSaleFixture) uuid.UUID { return f.quarter }

// 续费之后再改短（对照）：买月 → 续月 → 后台改短到付款后 2 天。第一段剩 2 天，续的那段在到期之后，一天也用不上，退 0。
func TestNodeSalesRefundRenewThenShortenPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "续费后改短")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	first := e.buyNode(t, ctx, u, f.month, "rs-1").OrderID
	start := e.fulfilledAt(t, ctx, first)
	d1 := spanDays(start, e.grantEndOf(t, ctx, f.node, u))
	second := e.buyNode(t, ctx, u, f.month, "rs-2").OrderID
	e.setGrantEnd(t, ctx, f.node, u, start.Add(2*24*time.Hour))

	e.svc.now = func() time.Time { return e.fulfilledAt(t, ctx, second).Add(time.Hour) }
	got, _ := e.refundOf(t, ctx, f.node, u)
	mustEq(t, "续费后改短", got, money.MulRatio(dec("10"), 2, d1))
}

// 回填恢复到微秒（C2f 审查应改 1）：审计里的到期只到秒。新买的段终点 = 履约时刻按同一套周期推一期，秒以下与履约时刻相同；
// 续费的段接着前一段的精确终点。按回填的段算出的退款，在跨秒（预检时刻 = 终点截到秒）与整日（预检时刻 = 终点 − 整天）两种边界上
// 都与履约时记下的段一样。修之前回填的终点截到秒，跨秒那一刻少算一天。
func TestNodePeriodsBackfillSubsecondPG(t *testing.T) {
	backfill := backfillSQL(t)
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "回填精度")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	o1 := e.buyNode(t, ctx, u, f.month, "sub-1").OrderID
	end1 := e.grantEndOf(t, ctx, f.node, u)
	o2 := e.buyNode(t, ctx, u, f.month, "sub-2").OrderID
	end2 := e.grantEndOf(t, ctx, f.node, u)
	if end1.Truncate(time.Second).Equal(end1) {
		t.Fatal("夹具的到期时刻正好落在整秒上，测不出截断")
	}
	moments := map[string]time.Time{
		"第一段跨秒": end1.Truncate(time.Second).Add(-24 * time.Hour), "第一段整日": end1.Add(-24 * time.Hour),
		"第二段跨秒": end2.Truncate(time.Second).Add(-24 * time.Hour), "第二段整日": end2.Add(-24 * time.Hour),
	}
	want := map[string]decimal.Decimal{}
	for name, at := range moments {
		e.svc.now = func() time.Time { return at }
		want[name], _ = e.refundOf(t, ctx, f.node, u)
	}

	e.dropPeriods(t, ctx, o1, o2)
	e.mustExec(t, ctx, `CREATE TEMP TABLE backfilled_periods (LIKE order_node_periods INCLUDING DEFAULTS) ON COMMIT DROP`)
	e.mustExec(t, ctx, backfill)
	e.mustExec(t, ctx, `INSERT INTO order_node_periods (order_id, grant_id, starts_at, ends_at)
		SELECT order_id, grant_id, starts_at, ends_at FROM backfilled_periods WHERE order_id IN ?`, []uuid.UUID{o1, o2})
	if n := e.count(t, ctx, `SELECT count(*) FROM order_node_periods WHERE order_id IN ?`, []uuid.UUID{o1, o2}); n != 2 {
		t.Fatalf("两张单都该回填出段，得 %d", n)
	}
	for name, at := range moments {
		e.svc.now = func() time.Time { return at }
		got, _ := e.refundOf(t, ctx, f.node, u)
		mustEq(t, name+"：回填的段与履约记的段退款相同", got, want[name])
	}
}

// 链尾对不上授权现在的到期时补上界（C2f 第三轮审查应改 4，守 00199 的 date_trunc('second', g.expires_at) = l.exp_sec）：
// 后台送 → 付费续月（链头是送的，续费的秒以下要从授权到期取）→ 授权到期又被改成秒与秒以下都不同的值、审计没留下（审计缺失）。
// 这时链尾记的到期与授权现在的到期截到秒对不上，取不到秒以下，续费的段终点 = 审计里的到期 + 999999 微秒；
// 去掉这个条件会拿新到期的秒以下（这里是 0.25 秒）。
func TestNodePeriodsBackfillChainTailMismatchPG(t *testing.T) {
	backfill := backfillSQL(t)
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "链尾对不上")
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	giftEnd := time.Now().AddDate(0, 1, 0)
	g, err := e.subs.CreateNodeGrant(ctx, subsvc.NodeGrantInput{NodeID: f.node, UserID: u, ExpiresAt: &giftEnd})
	if err != nil {
		t.Fatal(err)
	}
	o := e.buyNode(t, ctx, u, f.month, "tail-1").OrderID
	renewEnd := e.grantEndOf(t, ctx, f.node, u)
	e.setGrantEnd(t, ctx, f.node, u, renewEnd.Truncate(time.Second).Add(7*24*time.Hour+250*time.Millisecond))
	e.mustExec(t, ctx, `SET LOCAL session_replication_role = replica`)
	upd := `FROM audit_events WHERE action = 'node.grant_update' AND COALESCE(data->>'grant_id', data->'after'->>'grant_id') = ?`
	if n := e.count(t, ctx, `SELECT count(*) `+upd, g.ID.String()); n != 1 {
		t.Fatalf("夹具应有 1 条改到期的审计，得 %d", n)
	}
	e.mustExec(t, ctx, `DELETE `+upd, g.ID.String())
	e.mustExec(t, ctx, `SET LOCAL session_replication_role = origin`)
	e.dropPeriods(t, ctx, o)

	e.mustExec(t, ctx, `CREATE TEMP TABLE backfilled_periods (LIKE order_node_periods INCLUDING DEFAULTS) ON COMMIT DROP`)
	e.mustExec(t, ctx, backfill)
	var end time.Time
	if err := e.row(ctx, `SELECT ends_at FROM backfilled_periods WHERE order_id = ?`, o).Scan(&end); err != nil {
		t.Fatal(err)
	}
	if want := renewEnd.Truncate(time.Second).Add(999999 * time.Microsecond); !end.Equal(want) {
		t.Fatalf("链尾对不上授权到期时应补上界：得 %s，期望 %s", end.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
}
