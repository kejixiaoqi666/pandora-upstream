package service

// 分销中心的单：按后台折扣的单价、只用余额、整批一个事务（余额不够或超了每日上限整批回滚，不会扣了钱只开一半）；
// 续费只认自己的分销订阅、零售路径碰不到；销毁按剩余价值退回余额（待激活全额），同一份只退一次，账本配平。

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestResellerPrice(t *testing.T) {
	cases := []struct {
		retail string
		bp     int
		want   string
	}{
		{"30.00", 2000, "24.00"},
		{"9.99", 1500, "8.49"}, // 8.4915 向零截断
		{"10.00", 0, "10.00"},
		{"10.00", 10000, "0.00"},
		{"10.00", 12000, "0.00"}, // 越界按上限
		{"10.00", -5, "10.00"},
	}
	for _, c := range cases {
		if got := resellerPrice(dec(c.retail), c.bp); !got.Equal(dec(c.want)) {
			t.Fatalf("resellerPrice(%s, %d) = %s want %s", c.retail, c.bp, got, c.want)
		}
	}
}

func resellerBatch(user, planID, priceID uuid.UUID, n int) ResellerBatch {
	labels := make([]string, n)
	for i := range labels {
		labels[i] = "客户 " + string(rune('A'+i))
	}
	return ResellerBatch{
		UserID: user, PlanID: planID, PriceID: priceID, Labels: labels,
		DiscountBP: 2000, DailyLimit: 0, DayStart: time.Now().Add(-time.Hour),
		Actor: Actor{Kind: ActorUser, ID: &user},
	}
}

func TestResellerOpenBatch(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	planID, _, priceID := e.mkPlan(t, ctx, 3000, "month")
	e.giveBalance(t, ctx, user, 10000)

	got, err := e.svc.OpenResellerBatch(ctx, resellerBatch(user, planID, priceID, 3))
	if err != nil {
		t.Fatalf("批量开: %v", err)
	}
	mustEq(t, "单价", got.UnitPrice, dec("24.00"))
	mustEq(t, "合计", got.Total, dec("72.00"))
	mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("28.00"))
	if len(got.SubscriptionIDs) != 3 {
		t.Fatalf("应开 3 份，got %d", len(got.SubscriptionIDs))
	}
	for i, id := range got.SubscriptionIDs {
		sub, err := e.subs.Get(ctx, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !sub.Reseller || !sub.ActivationPending || sub.Label == nil || *sub.Label != "客户 "+string(rune('A'+i)) {
			t.Fatalf("第 %d 份应是带备注的待激活分销订阅: %+v", i+1, sub)
		}
		mustEq(t, "订阅价格快照", sub.Price.Amount, dec("24.00"))
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM orders WHERE user_id = ? AND channel = 'reseller' AND kind = 'new' AND status = 'fulfilled'
	                         AND total_amount = 24.00 AND balance_applied = 24.00 AND payable_amount = 0 AND discount_amount = 0`, user); n != 3 {
		t.Fatalf("应有 3 张已履约的分销新购单，got %d", n)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM commission_entries c JOIN orders o ON o.id = c.order_id WHERE o.user_id = ?`, user); n != 0 {
		t.Fatalf("分销单不该计佣，got %d", n)
	}
	// 不发「套餐已开通」与收款提醒
	paid, err := e.svc.PaidForNotify(ctx, time.Time{}, uuid.Nil, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range paid {
		if p.UserID == user {
			t.Fatalf("分销单不该进付款通知: %+v", p)
		}
	}
	// 分销订阅不进他自己的「我的套餐」，也不占门户的每人份数
	us, err := e.subs.ByUser(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	if len(us.Subscriptions) != 0 {
		t.Fatalf("我的套餐不该有分销订阅: %d", len(us.Subscriptions))
	}
	e.assertNoDrift(t, ctx)
}

func TestResellerOpenBatchAllOrNothing(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	planID, _, priceID := e.mkPlan(t, ctx, 3000, "month")
	e.giveBalance(t, ctx, user, 5000) // 够 2 份（48.00），不够 3 份

	_, err := e.svc.OpenResellerBatch(ctx, resellerBatch(user, planID, priceID, 3))
	if !errors.Is(err, ErrResellerBalance) {
		t.Fatalf("余额不够应整批拒绝，got %v", err)
	}
	mustEq(t, "余额不动", e.balanceOf(t, ctx, user), dec("50.00"))
	if n := e.count(t, ctx, `SELECT count(*) FROM orders WHERE user_id = ?`, user); n != 0 {
		t.Fatalf("不该留下任何订单，got %d", n)
	}

	// 每日上限：今天已开 2 份、上限 3，再开 2 份拒绝，开 1 份可以
	in := resellerBatch(user, planID, priceID, 2)
	in.DailyLimit = 3
	if _, err := e.svc.OpenResellerBatch(ctx, in); err != nil {
		t.Fatalf("开 2 份: %v", err)
	}
	e.giveBalance(t, ctx, user, 10000) // 余额充足，拒绝只能是因为上限
	if _, err := e.svc.OpenResellerBatch(ctx, in); codeOf(err) != errs.Conflict || errors.Is(err, ErrResellerBalance) {
		t.Fatalf("超出每日上限应 409，got %v", err)
	}
	in = resellerBatch(user, planID, priceID, 1)
	in.DailyLimit = 3
	if _, err := e.svc.OpenResellerBatch(ctx, in); err != nil {
		t.Fatalf("上限内再开 1 份: %v", err)
	}
	// 昨天开的不算今天的
	in.DayStart = time.Now().Add(time.Minute)
	e.giveBalance(t, ctx, user, 2400)
	if _, err := e.svc.OpenResellerBatch(ctx, in); err != nil {
		t.Fatalf("换一天再开: %v", err)
	}
	e.assertNoDrift(t, ctx)
}

func TestResellerRenewAndRetailCannotTouch(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	other := e.mkUser(t, ctx)
	planID, _, priceID := e.mkPlan(t, ctx, 3000, "month")
	e.giveBalance(t, ctx, user, 10000)
	opened, err := e.svc.OpenResellerBatch(ctx, resellerBatch(user, planID, priceID, 2))
	if err != nil {
		t.Fatal(err)
	}
	before, err := e.subs.Get(ctx, opened.SubscriptionIDs[0], nil)
	if err != nil {
		t.Fatal(err)
	}

	// 零售续费、别人的分销续费都当作不存在
	if _, err := e.svc.CreateRenewalOrder(asUser(ctx, user), RenewalOrderInput{SubscriptionID: before.ID}); !errors.Is(err, subsvc.ErrNotFound) {
		t.Fatalf("门户续费不该碰到分销订阅，got %v", err)
	}
	e.giveBalance(t, ctx, other, 10000)
	if _, err := e.svc.RenewResellerBatch(ctx, ResellerRenewals{
		UserID: other, SubscriptionIDs: opened.SubscriptionIDs[:1], DiscountBP: 2000, Actor: Actor{Kind: ActorUser, ID: &other},
	}); !errors.Is(err, subsvc.ErrNotFound) {
		t.Fatalf("续别人的分销订阅应 not found，got %v", err)
	}
	if _, err := e.svc.DestroyReseller(ctx, other, before.ID, Actor{Kind: ActorUser, ID: &other}); !errors.Is(err, subsvc.ErrNotFound) {
		t.Fatalf("销毁别人的分销订阅应 not found，got %v", err)
	}

	got, err := e.svc.RenewResellerBatch(ctx, ResellerRenewals{
		UserID: user, SubscriptionIDs: opened.SubscriptionIDs, DiscountBP: 2000, Actor: Actor{Kind: ActorUser, ID: &user},
	})
	if err != nil {
		t.Fatalf("批量续费: %v", err)
	}
	if got.Count != 2 {
		t.Fatalf("应续 2 份，got %d", got.Count)
	}
	mustEq(t, "续费合计", got.Total, dec("48.00"))
	mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("4.00"))
	after, err := e.subs.Get(ctx, before.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ActivationPending || !after.PeriodEnd.Equal(subsvc.PeriodEndFor(before.PeriodEnd, before.Price)) {
		t.Fatalf("待激活续费应接在占位期末之后: before=%s after=%s", before.PeriodEnd, after.PeriodEnd)
	}
	// 余额只剩 4.00：再续一份整批拒绝、余额不动
	if _, err := e.svc.RenewResellerBatch(ctx, ResellerRenewals{
		UserID: user, SubscriptionIDs: opened.SubscriptionIDs[:1], DiscountBP: 2000, Actor: Actor{Kind: ActorUser, ID: &user},
	}); !errors.Is(err, ErrResellerBalance) {
		t.Fatalf("余额不够续费应拒绝，got %v", err)
	}
	mustEq(t, "余额不动", e.balanceOf(t, ctx, user), dec("4.00"))
	e.assertNoDrift(t, ctx)
}

func TestResellerDestroyRefund(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	planID, _, priceID := e.mkPlan(t, ctx, 3000, "month")
	e.giveBalance(t, ctx, user, 4800)
	opened, err := e.svc.OpenResellerBatch(ctx, resellerBatch(user, planID, priceID, 2))
	if err != nil {
		t.Fatal(err)
	}
	mustEq(t, "开完余额", e.balanceOf(t, ctx, user), dec("0.00"))
	actor := Actor{Kind: ActorUser, ID: &user}

	// 待激活、在手里压了 40 天（占位期末早已过去）：仍全额退
	e.mustExec(t, ctx, `UPDATE subscriptions SET current_period_start = current_period_start - interval '40 days',
	                    current_period_end = current_period_end - interval '40 days' WHERE id = ?`, opened.SubscriptionIDs[0])
	refund, err := e.svc.DestroyReseller(ctx, user, opened.SubscriptionIDs[0], actor)
	if err != nil {
		t.Fatalf("销毁待激活: %v", err)
	}
	mustEq(t, "待激活退款", refund, dec("24.00"))
	mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("24.00"))
	if _, err := e.svc.DestroyReseller(ctx, user, opened.SubscriptionIDs[0], actor); !errors.Is(err, subsvc.ErrAlreadyTerminated) {
		t.Fatalf("重复销毁应拒绝，got %v", err)
	}
	mustEq(t, "重复销毁不再退", e.balanceOf(t, ctx, user), dec("24.00"))
	if n := e.count(t, ctx, `SELECT count(*) FROM ledger_transactions WHERE kind = ? AND source_type = 'subscription' AND source_id = ?`,
		string(ledgersvc.KindResellerRefund), opened.SubscriptionIDs[0]); n != 1 {
		t.Fatalf("退款流水应有 1 笔，got %d", n)
	}
	var status string
	var closed bool
	if err := e.row(ctx, `SELECT status, renewal_closed_at IS NOT NULL FROM subscriptions WHERE id = ?`, opened.SubscriptionIDs[0]).Scan(&status, &closed); err != nil {
		t.Fatal(err)
	}
	if status != subsvc.StatusExpired || !closed {
		t.Fatalf("销毁后应已停用: status=%s closed=%v", status, closed)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`, opened.SubscriptionIDs[0]); n != 0 {
		t.Fatalf("销毁后链接应吊销，还有 %d 条有效", n)
	}

	// 已激活、用了一半：只退剩下的一半（不能超过剩余价值）
	second := opened.SubscriptionIDs[1]
	e.mustExec(t, ctx, `UPDATE subscriptions SET activation_pending = false,
	                    current_period_start = now() - interval '15 days', current_period_end = now() + interval '15 days' WHERE id = ?`, second)
	e.mustExec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '15 days', period_end = now() + interval '15 days' WHERE subscription_id = ?`, second)
	refund, err = e.svc.DestroyReseller(ctx, user, second, actor)
	if err != nil {
		t.Fatalf("销毁已激活: %v", err)
	}
	// 付费时长按「周期起点 + 一个月」算（与换套餐同一份折算），起点挪到 15 天前，这个月 30 或 31 天：24 × 15/31 ≈ 11.61 到 24 × 15/30 = 12.00
	if refund.LessThan(dec("11.50")) || refund.GreaterThan(dec("12.00")) {
		t.Fatalf("用了一半应退 11.50–12.00，got %s", refund.StringFixed(2))
	}
	mustEq(t, "余额", e.balanceOf(t, ctx, user), dec("24.00").Add(refund))
	e.assertNoDrift(t, ctx)
}
