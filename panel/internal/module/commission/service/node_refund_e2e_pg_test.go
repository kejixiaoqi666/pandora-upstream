package service

// 单买节点付了款却没开通、整单退回余额（order 的 refundEmptyNodePurchase，待拍板第 65 项；PR #73 审查 B1）：
// 结算时已给邀请人计的佣金要转人工复核、只能作废，冻结期过了也不能被自动解冻、付出去。

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

func TestNodePurchaseRefundSendsCommissionToReview(t *testing.T) {
	e, ctx := newOEEnv(t, false)
	code := "epay-" + randHex(8)
	e.oeMkPayProvider(t, ctx, code)
	admin := oeUser(t, e, ctx)
	adm := adminCtx(ctx, admin)
	referrer := oeUser(t, e, ctx)
	buyer := oeUser(t, e, ctx)
	oeRefer(t, e, ctx, buyer, referrer)
	oeSetConfig(t, e, ctx, admin, 10, 3, "10.00", "every_order")

	// 节点商品（月付 10 元）
	planID, planPrice := e.oeMkPlan(t, ctx, 3000)
	var server, node uuid.UUID
	if err := e.row(ctx, `INSERT INTO servers (name, status, last_heartbeat_at) VALUES (?, 'ready', now()) RETURNING id`, "srv-"+randHex(8)).Scan(&server); err != nil {
		t.Fatal(err)
	}
	if err := e.row(ctx, `INSERT INTO nodes (name, display_name, server_id, serving_status, node_type, server_host, server_port, listen_l4,
		protocol_schema_version, protocol_config, allow_standalone_sale) VALUES (?, '退款专线', ?, 'active', 'vless', 'node.example.test', 24001, 'tcp', 1, '{}'::jsonb, true) RETURNING id`,
		"nref-"+randHex(6), server).Scan(&node); err != nil {
		t.Fatal(err)
	}
	prod, err := e.catalog.CreateNodeProduct(adm, catalogsvc.NodeProductInput{
		PlanID: planID, NodeID: node, Name: "退款专线", AllowNew: true, AllowRenewal: true,
		Prices: []catalogsvc.NodePriceInput{{Interval: "month", IntervalCount: 1, Amount: dec2("10")}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 买家持有 3 天后到期的授权，下一张续费单，付款前管理员把授权改成长期有效：付款后什么也没开
	var versionID uuid.UUID
	if err := e.row(ctx, `SELECT current_version_id FROM plans WHERE id = ?`, planID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	pid := planPrice
	sub, err := e.subs.Provision(ctx, subsvc.Provision{
		UserID: buyer, PlanID: planID, PlanVersionID: versionID,
		Price: subsvc.PriceSnapshot{PriceID: &pid, Amount: money.FromCents(3000), Interval: "month", IntervalCount: 1},
		Actor: subsvc.Actor{Kind: subsvc.ActorSystem},
	})
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(72 * time.Hour)
	g, err := e.subs.CreateNodeGrant(adm, subsvc.NodeGrantInput{NodeID: node, UserID: buyer, SubscriptionID: &sub.ID, ExpiresAt: &exp})
	if err != nil {
		t.Fatal(err)
	}
	c, err := e.order.CreateNodeOrder(userCtx(ctx, buyer), ordersvc.NodeOrderInput{PriceID: prod.Prices[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.subs.UpdateNodeGrant(adm, g.ID, subsvc.NodeGrantPatch{ClearExpiry: true}); err != nil {
		t.Fatal(err)
	}
	outNo, cents := oePay(t, e, ctx, buyer, c.OrderID, code)
	if ack, err := e.payments.HandleWebhook(ctx, code, oeEpayInbound("pay-"+randHex(8), outNo, cents)); err != nil || !oeAckOK(ack) {
		t.Fatalf("回调 %s %v", ack.Body, err)
	}
	if bal := oeLedgerBalance(t, e, ctx, buyer, ledgersvc.UserBalance); !bal.Equal(dec2("10")) {
		t.Fatalf("退回余额 %s，期望 10", bal)
	}

	// 计了一条佣金（10 × 10%），已转人工复核、原因写明已退款
	var (
		entryID uuid.UUID
		review  bool
		reason  *string
	)
	if err := e.row(ctx, `SELECT id, review_required, review_reason FROM commission_entries WHERE order_id = ?`, c.OrderID).
		Scan(&entryID, &review, &reason); err != nil {
		t.Fatalf("佣金条目: %v", err)
	}
	if !review || reason == nil || *reason != reviewRefundedReason {
		t.Fatalf("退款后条目 review=%v reason=%v，期望转复核「%s」", review, reason, reviewRefundedReason)
	}
	page, err := e.commission.AdminReviewEntries(adm, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range page.Entries {
		if r.ID == entryID {
			found = r.ReviewSource == ReviewSourceOrderRefunded
		}
	}
	if !found {
		t.Fatalf("待复核列表里该有这条且来源是 %s: %+v", ReviewSourceOrderRefunded, page.Entries)
	}

	// 冻结期过了：自动解冻跳过它，邀请人的可提现仍是 0
	e.oeMustExec(t, ctx, `UPDATE commission_entries SET frozen_until = now() - interval '1 second' WHERE id = ?`, entryID)
	if _, err := e.commission.SettleDue(ctx, SettleBatchDefault); err != nil {
		t.Fatal(err)
	}
	if bal := oeLedgerBalance(t, e, ctx, referrer, ledgersvc.UserCommissionAvailable); !bal.IsZero() {
		t.Fatalf("已退款单的佣金被解冻进了可提现 %s", bal)
	}

	// 只能作废：通过回 409，作废后冲回计提
	if _, err := e.commission.ReviewEntry(adm, entryID, true, ""); !errors.Is(err, ErrEntryOrderRefunded) {
		t.Fatalf("通过已退款单的佣金应回 ErrEntryOrderRefunded，got %v", err)
	}
	status, err := e.commission.ReviewEntry(adm, entryID, false, "订单已退款，作废")
	if err != nil || status != EntryVoided {
		t.Fatalf("作废: status=%s err=%v", status, err)
	}
	if bal := oeLedgerBalance(t, e, ctx, referrer, ledgersvc.UserCommissionPending); !bal.IsZero() {
		t.Fatalf("作废后待结佣金 %s，期望 0", bal)
	}
	oeAssertNoDrift(t, e, ctx)
}
