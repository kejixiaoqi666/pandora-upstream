package service

// 删节点与节点购买结算并发（PR #79 审查阻塞 1、应改 1），以及后台送的授权上又付费续过时的退款（应改 2）。
// 并发用例真提交（newCommitEnv），用一个占着平台收入科目的事务强制交错：结算拿到商品共享锁后卡在科目上，
// 删节点卡在下架商品上，再放开科目。

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	noderepo "github.com/aegispanel/aegis/internal/module/node/repo"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// raceSales 是 app 的 nodeSales 适配器在测试里的同款。
type raceSales struct{ o *Service }

func impactOf(n NodeSales) nodesvc.NodeSalesImpact {
	return nodesvc.NodeSalesImpact{ActiveProducts: n.ActiveProducts, RefundUsers: len(n.Refunds), RefundTotal: n.RefundTotal, VoidOnlyUsers: n.VoidOnly, PaidGrants: n.PaidGrants}
}

func (a raceSales) PreviewNodeSales(ctx context.Context, nodeID uuid.UUID) (nodesvc.NodeSalesImpact, error) {
	n, err := a.o.PreviewNodeSales(ctx, nodeID)
	return impactOf(n), err
}

func (a raceSales) WindDownNodeSales(ctx context.Context, nodeID uuid.UUID, name string, exp decimal.Decimal) (nodesvc.NodeSalesImpact, error) {
	n, err := a.o.WindDownNodeSales(ctx, nodeID, name, exp)
	return impactOf(n), err
}

// raceEnv 是真提交的 order 环境，外加一个能删节点的 node service。
func raceEnv(t *testing.T) (*env, context.Context, *nodesvc.Service, nodeSaleFixture) {
	t.Helper()
	e, ctx := newCommitEnv(t)
	cat := nodeShopEnv(t, e)
	_, rdb := testkit.Redis(t)
	ns := nodesvc.New(noderepo.New(testkit.DB(t)), e.txm, e.svc.audit.(*auditsvc.Service), rdb)
	ns.UseDevices(nil, nil, e.users, nil)
	ns.UseNodeSales(raceSales{o: e.svc})
	e.mkPayProvider(t, ctx, "epay-ns")
	return e, ctx, ns, mkNodeSale(t, e, ctx, cat, "并发节点")
}

// holdRevenue 开一个事务锁住平台收入科目，返回放开它的函数。
func holdRevenue(t *testing.T) func() {
	t.Helper()
	h := testkit.DB(t).Conn(context.Background()).Begin()
	if err := h.Exec(`SELECT id FROM ledger_accounts WHERE account_type = 'platform_revenue' FOR UPDATE`).Error; err != nil {
		t.Fatal(err)
	}
	return func() { h.Rollback() }
}

// waitLockedOn 等到有会话卡在锁上、语句含 frag。
func waitLockedOn(t *testing.T, e *env, ctx context.Context, frag string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var n int64
		_ = e.row(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query ILIKE ?`, "%"+frag+"%").Scan(&n)
		if n > 0 {
			return
		}
	}
	t.Fatalf("没等到卡在 %q 上的会话", frag)
}

func deadlocked(err error) bool { return err != nil && strings.Contains(err.Error(), "40P01") }

// deleteAfterSettle 让 settle 先卡在平台收入科目上，再让删节点卡在下架商品上，然后放开科目；返回两边的错误。
func deleteAfterSettle(t *testing.T, e *env, ctx context.Context, ns *nodesvc.Service, node uuid.UUID, settle func() error) (settleErr, delErr error) {
	t.Helper()
	prev, err := e.svc.PreviewNodeSales(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	rv := e.count(t, ctx, `SELECT row_version FROM nodes WHERE id = ?`, node)
	release := holdRevenue(t)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); settleErr = settle() }()
	waitLockedOn(t, e, ctx, "ledger_accounts")
	wg.Add(1)
	go func() {
		defer wg.Done()
		delErr = ns.DeleteNode(asAdmin(ctx, uuid.New()), node, rv, "", prev.RefundTotal)
	}()
	waitLockedOn(t, e, ctx, "UPDATE node_products")
	release()
	wg.Wait()
	return settleErr, delErr
}

func (e *env) nodeRefunded(t *testing.T, ctx context.Context, user uuid.UUID) decimal.Decimal {
	t.Helper()
	var sum decimal.Decimal
	if err := e.row(ctx, `SELECT coalesce(sum(le.amount), 0) FROM ledger_transactions x
		JOIN ledger_entries le ON le.transaction_id = x.id JOIN ledger_accounts a ON a.id = le.account_id
		WHERE x.kind = 'node_grant_refund' AND a.account_type = 'user_balance' AND a.owner_user_id = ?`, user).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	return sum
}

// 续费结算先提交、删节点后到：删节点必须发现授权变了回 409、一分不退；重看预检再删，退的是两段（10 + 27）。
// 修之前删节点在收回前重读授权，核对恒等，结果只退了第一段的 10 元、续费的 27 元连同授权一起没了。
func TestNodeDeleteAfterRenewalSettlePG(t *testing.T) {
	e, ctx, ns, f := raceEnv(t)
	u := e.mkUser(t, ctx)
	e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
	e.buyNode(t, ctx, u, f.month, "race-r1")
	c, err := e.svc.CreateNodeOrder(asUser(ctx, u), NodeOrderInput{PriceID: f.quarter})
	if err != nil {
		t.Fatal(err)
	}
	intent, err := e.svc.Pay(asUser(ctx, u), PayInput{OrderID: c.OrderID, Provider: "epay-ns"})
	if err != nil {
		t.Fatal(err)
	}
	amt, _ := money.ToCents(intent.Amount)
	settleErr, delErr := deleteAfterSettle(t, e, ctx, ns, f.node, func() error {
		_, err := e.payments.HandleWebhook(ctx, "epay-ns", epayInbound("race-r2", intent.OutTradeNo, amt))
		return err
	})
	if settleErr != nil {
		t.Fatalf("续费结算：%v", settleErr)
	}
	if codeOf(delErr) != errs.Conflict {
		t.Fatalf("续费已提交，删节点应 409 让管理员重看预检，得 %v；已退 %s", delErr, e.nodeRefunded(t, ctx, u))
	}
	if got := e.nodeRefunded(t, ctx, u); !got.IsZero() {
		t.Fatalf("409 了却退了 %s", got)
	}

	prev, err := e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	mustEq(t, "重看预检：两段都没用，全退", prev.RefundTotal, dec("37"))
	rv := e.count(t, ctx, `SELECT row_version FROM nodes WHERE id = ?`, f.node)
	if err := ns.DeleteNode(asAdmin(ctx, uuid.New()), f.node, rv, "", prev.RefundTotal); err != nil {
		t.Fatal(err)
	}
	mustEq(t, "实退 = 预检", e.nodeRefunded(t, ctx, u), dec("37"))
	if n := e.count(t, ctx, `SELECT count(*) FROM node_grants WHERE node_id = ? AND status = 'active'`, f.node); n != 0 {
		t.Fatalf("还有 %d 条有效授权", n)
	}
	e.assertNoDrift(t, ctx)
}

// 新买授权的结算（渠道回调、余额全额的零应付）与删节点交错：修之前删节点拿节点行 FOR UPDATE，
// 结算拿着商品共享锁插授权要节点行 KEY SHARE，两边互等 40P01。现在两边都不死锁，结果只能是删节点 409 或成功。
func TestNodeDeleteVsNewPurchaseNoDeadlockPG(t *testing.T) {
	for _, tc := range []struct {
		name   string
		settle func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) func() error
	}{
		{"渠道回调", func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) func() error {
			c, err := e.svc.CreateNodeOrder(asUser(ctx, u), NodeOrderInput{PriceID: f.month})
			if err != nil {
				t.Fatal(err)
			}
			intent, err := e.svc.Pay(asUser(ctx, u), PayInput{OrderID: c.OrderID, Provider: "epay-ns"})
			if err != nil {
				t.Fatal(err)
			}
			amt, _ := money.ToCents(intent.Amount)
			return func() error {
				_, err := e.payments.HandleWebhook(ctx, "epay-ns", epayInbound("race-new", intent.OutTradeNo, amt))
				return err
			}
		}},
		{"余额全额", func(t *testing.T, e *env, ctx context.Context, f nodeSaleFixture, u uuid.UUID) func() error {
			e.giveBalance(t, ctx, u, 5000)
			return func() error {
				_, err := e.svc.CreateNodeOrder(asUser(ctx, u), NodeOrderInput{PriceID: f.month, Checkout: Checkout{UseBalance: dec("10")}})
				return err
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ctx, ns, f := raceEnv(t)
			warm := e.mkUser(t, ctx) // 先买一单，建好平台收入等科目
			e.provision(t, ctx, warm, f.planID, f.versionID, f.planPrice, 3000)
			e.buyNode(t, ctx, warm, f.month, "race-warm-"+randHex(6))
			u := e.mkUser(t, ctx)
			e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
			settleErr, delErr := deleteAfterSettle(t, e, ctx, ns, f.node, tc.settle(t, e, ctx, f, u))
			if deadlocked(settleErr) || deadlocked(delErr) {
				t.Fatalf("死锁：结算 %v / 删除 %v", settleErr, delErr)
			}
			if settleErr != nil {
				t.Fatalf("结算：%v", settleErr)
			}
			if delErr != nil && codeOf(delErr) != errs.Conflict {
				t.Fatalf("删除只能 409 或成功，得 %v", delErr)
			}
			if n := e.count(t, ctx, `SELECT count(*) FROM node_grants g JOIN nodes n ON n.id = g.node_id
				WHERE n.deleted_at IS NOT NULL AND g.status = 'active'`); n != 0 {
				t.Fatalf("已删的节点上还有 %d 条有效授权", n)
			}
			e.assertNoDrift(t, ctx)
		})
	}
}

// 后台送了 5 天，用户又付 27 元续了一个季度（续在送的那条上，来源仍是 admin）：按有没有购买单退，不看来源。
// 付费段接在送的那段之后、一天没用，全退 27；只有送的那条的人只作废不退（第 32 项）。修之前前者退 0、算作只作废。
func TestNodeSalesRefundPaidRenewalOnAdminGrantPG(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	e.mkPayProvider(t, ctx, "epay-ns")
	f := mkNodeSale(t, e, ctx, cat, "送后续费")
	paid, giftOnly := e.mkUser(t, ctx), e.mkUser(t, ctx)
	giftEnd := time.Now().Add(5 * 24 * time.Hour)
	for _, u := range []uuid.UUID{paid, giftOnly} {
		e.provision(t, ctx, u, f.planID, f.versionID, f.planPrice, 3000)
		if _, err := e.subs.CreateNodeGrant(ctx, subsvc.NodeGrantInput{NodeID: f.node, UserID: u, ExpiresAt: &giftEnd}); err != nil {
			t.Fatal(err)
		}
	}
	e.buyNode(t, ctx, paid, f.quarter, "gift-renew")
	if src := e.strCol(t, ctx, `SELECT source FROM node_grants WHERE node_id = ? AND user_id = ? AND status = 'active'`, f.node, paid); src != subsvc.NodeGrantSourceAdmin {
		t.Fatalf("续费后来源应仍是 admin，得 %s", src)
	}

	n, err := e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	if len(n.Refunds) != 1 || n.Refunds[0].UserID != paid || n.VoidOnly != 1 {
		t.Fatalf("应退 1 人（付费续过的）、只作废 1 人（只有送的），得 %+v", n)
	}
	mustEq(t, "付费段一天没用，全退", n.RefundTotal, dec("27"))

	// 用到付费段的第 10 天：送的 5 天已过、付费段用了 10 天，退 27 × 剩余天数 ÷ 总天数
	end := e.grantEndOf(t, ctx, f.node, paid)
	segStart := end.AddDate(0, -3, 0)
	e.svc.now = func() time.Time { return segStart.Add(10*24*time.Hour - time.Hour) }
	total := int64((end.Sub(segStart) + 12*time.Hour) / (24 * time.Hour))
	n, err = e.svc.PreviewNodeSales(ctx, f.node)
	if err != nil {
		t.Fatal(err)
	}
	mustEq(t, "付费段第 10 天", n.RefundTotal, money.MulRatio(dec("27"), total-9, total))
}

// 节点单履约为空、已整单退回余额（C1a 的 node_purchase_refund）之后，管理员又把长期授权改回有到期日：删节点时这张单不算
// 一段已付时长，不再退第二次（只作废）。没有这道排除时，它会被当成授权末尾的付费段按剩余天数再退一遍。
func TestNodeSalesSkipsRefundedEmptyPurchasePG(t *testing.T) {
	e, ctx := newEnv(t)
	e.svc.UseAlerts(&spyAlerts{})
	e.mkPayProvider(t, ctx, "epay-nskip")
	node, price, planID, versionID, planPrice := nodeRefundFixture(t, e, ctx)
	user, orderID := pendingRenewalThenLongTerm(t, e, ctx, node, price, planID, versionID, planPrice, true)
	if !ackOK(e.payAndNotify(t, ctx, user, orderID, "epay-nskip", "ref-nskip-1")) {
		t.Fatal("回调未确认")
	}
	if n := e.nodeRefunds(t, ctx, orderID); n != 1 {
		t.Fatalf("履约为空该整单退回 1 笔，实际 %d", n)
	}
	grants, err := e.subs.NodeGrantsOnNode(ctx, node)
	if err != nil || len(grants) != 1 {
		t.Fatalf("授权 %v %v", grants, err)
	}
	exp := time.Now().Add(20 * 24 * time.Hour)
	if _, err := e.subs.UpdateNodeGrant(asAdmin(ctx, e.mkUser(t, ctx)), grants[0].ID, subsvc.NodeGrantPatch{ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	p, err := e.svc.PreviewNodeSales(ctx, node)
	if err != nil {
		t.Fatal(err)
	}
	if !p.RefundTotal.IsZero() || len(p.Refunds) != 0 || p.VoidOnly != 1 {
		t.Fatalf("已整单退回的单不该再退：%+v", p)
	}
}

// pauseAfterWindDown 让删服务器在节点收尾返回之后停住，放行前不往下走（退役、提交）。
type pauseAfterWindDown struct {
	raceSales
	paused, released chan struct{}
}

func (p pauseAfterWindDown) WindDownNodeSales(ctx context.Context, nodeID uuid.UUID, name string, exp decimal.Decimal) (nodesvc.NodeSalesImpact, error) {
	n, err := p.raceSales.WindDownNodeSales(ctx, nodeID, name, exp)
	close(p.paused)
	<-p.released
	return n, err
}

// 删服务器收尾之后、退役之前有人给这个节点上架新商品（C2f 审查应改 2）：删服务器先按节点 → 服务器的锁序锁住名下节点，
// 核对、收尾、退役都在这把锁下，上架（锁节点行 FOR UPDATE）等它提交后读到节点已退役、拒绝，不会留下挂在退役节点上的在售商品。
// 修之前删服务器不锁节点，上架在收尾之后提交，删除照样把节点退役，在售商品留在退役节点上，没有按第 86 项挡。
func TestServerDeleteVsCreateNodeProductPG(t *testing.T) {
	e, ctx, ns, f := raceEnv(t)
	cat := e.svc.catalog.(*catalogsvc.Service)
	if _, err := cat.ArchiveNodeProduct(ctx, f.product, 1); err != nil {
		t.Fatal(err)
	}
	var server uuid.UUID
	var rv int64
	if err := e.row(ctx, `SELECT s.id, s.row_version FROM servers s JOIN nodes n ON n.server_id = s.id WHERE n.id = ?`, f.node).Scan(&server, &rv); err != nil {
		t.Fatal(err)
	}
	gate := pauseAfterWindDown{raceSales: raceSales{o: e.svc}, paused: make(chan struct{}), released: make(chan struct{})}
	ns.UseNodeSales(gate)

	deleted := make(chan error, 1)
	go func() { deleted <- ns.DeleteServer(ctx, server, rv) }()
	<-gate.paused
	created := make(chan error, 1)
	go func() {
		_, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{
			PlanID: f.planID, NodeID: f.node, Name: "收尾后上架", AllowNew: true, AllowRenewal: true,
			Prices: []catalogsvc.NodePriceInput{{Interval: "month", IntervalCount: 1, Amount: dec("10")}},
		})
		created <- err
	}()
	select {
	case err := <-created:
		close(gate.released)
		t.Fatalf("删服务器持着节点锁时上架不该提交（%v；删服务器 %v）", err, <-deleted)
	case <-time.After(300 * time.Millisecond):
	}
	close(gate.released)
	if err := <-deleted; err != nil {
		t.Fatal(err)
	}
	if err := <-created; errs.As(err) == nil || errs.As(err).Code != errs.ValidationFailed {
		t.Fatalf("节点退役后上架应 422，得 %v", err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM node_products WHERE node_id = ? AND status = 'active'`, f.node); n != 0 {
		t.Fatalf("退役的节点上不该有在售商品，有 %d 个", n)
	}
}

// 删服务器与心跳交错（C2f 第二轮审查应改 4）：心跳一条语句先改 servers 再改 nodes，删服务器要与它同序，先锁服务器、再按 id 锁名下节点。
// 强制交错：另一个事务占着 id 较大的节点 → 删服务器开始，卡在它上面 → 心跳进来、卡在删服务器手里的节点上 → 放开。
// 修之前删服务器先锁节点：手里有 id 较小的节点时心跳已改了 servers，放开后删服务器去锁服务器、心跳等节点，40P01。
func TestServerDeleteVsHeartbeatNoDeadlockPG(t *testing.T) {
	e, ctx, ns, f := raceEnv(t)
	if _, err := e.svc.catalog.(*catalogsvc.Service).ArchiveNodeProduct(ctx, f.product, 1); err != nil {
		t.Fatal(err)
	}
	var server uuid.UUID
	var rv int64
	if err := e.row(ctx, `SELECT s.id, s.row_version FROM servers s JOIN nodes n ON n.server_id = s.id WHERE n.id = ?`, f.node).Scan(&server, &rv); err != nil {
		t.Fatal(err)
	}
	var other uuid.UUID
	if err := e.row(ctx, `INSERT INTO nodes (name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4,
		protocol_schema_version, protocol_config) VALUES (?, '同机第二个', ?, 'active', 'vless', 'node.example.test', 24002, 'tcp', 1, '{}'::jsonb) RETURNING id`,
		"同机-"+randHex(6), server).Scan(&other); err != nil {
		t.Fatal(err)
	}
	lo, hi := f.node, other
	if hi.String() < lo.String() {
		lo, hi = hi, lo
	}

	hold := testkit.DB(t).Conn(context.Background()).Begin()
	if err := hold.Exec(`SELECT id FROM nodes WHERE id = ? FOR UPDATE`, hi).Error; err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- ns.DeleteServer(ctx, server, rv) }()
	waitLockedOn(t, e, ctx, "FOR NO KEY UPDATE")
	beat := make(chan error, 1)
	go func() {
		at := time.Now()
		_, err := noderepo.New(testkit.DB(t)).RecordBeat(context.Background(), noderepo.BeatWrite{
			ServerID: server, At: at, InstanceStaleBefore: at, Rows: []noderepo.NodeRuntimeRow{{NodeID: lo, Status: "running"}},
		})
		beat <- err
	}()
	waitLockedOn(t, e, ctx, "jsonb_to_recordset")
	hold.Rollback()

	derr, berr := <-deleted, <-beat
	if deadlocked(derr) || deadlocked(berr) {
		t.Fatalf("删服务器与心跳死锁：删服务器 %v；心跳 %v", derr, berr)
	}
	if derr != nil || berr != nil {
		t.Fatalf("删服务器 %v；心跳 %v", derr, berr)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM nodes WHERE id IN ? AND serving_status = 'retired'`, []uuid.UUID{lo, hi}); n != 2 {
		t.Fatalf("两个在役节点都该退役，得 %d", n)
	}
}
