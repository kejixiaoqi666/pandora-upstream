package service

// 后台分销商列表的「卖出」「收入」：一条语句按人汇总，累计与 since 起的一段分开算；销毁退回按退款时刻计入，
// 早于 since 的单只进累计，没有分销单的人不出行。

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestResellerTotals(t *testing.T) {
	e, ctx := newEnv(t)
	a, b, idle := e.mkUser(t, ctx), e.mkUser(t, ctx), e.mkUser(t, ctx)
	planA, _, priceA := e.mkPlan(t, ctx, 3000, "month") // 八折 24.00
	planB, _, priceB := e.mkPlan(t, ctx, 5000, "month") // 八折 40.00
	e.giveBalance(t, ctx, a, 10000)
	e.giveBalance(t, ctx, b, 10000)

	opened, err := e.svc.OpenResellerBatch(ctx, resellerBatch(a, planA, priceA, 3))
	if err != nil {
		t.Fatal(err)
	}
	// 第一份的开通单挪到 40 天前：只算累计，不算这一段
	e.mustExec(t, ctx, `UPDATE orders SET created_at = created_at - interval '40 days'
	                    WHERE subscription_id = ? AND kind = 'new'`, opened.SubscriptionIDs[0])
	if _, err := e.svc.RenewResellerBatch(ctx, ResellerRenewals{
		UserID: a, SubscriptionIDs: opened.SubscriptionIDs[:1], DiscountBP: 2000, Actor: Actor{Kind: ActorUser, ID: &a},
	}); err != nil {
		t.Fatal(err)
	}
	// 销毁没用过的第三份：原数退回 24.00
	if _, err := e.svc.DestroyReseller(ctx, a, opened.SubscriptionIDs[2], Actor{Kind: ActorUser, ID: &a}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.OpenResellerBatch(ctx, resellerBatch(b, planB, priceB, 1)); err != nil {
		t.Fatal(err)
	}

	rows, err := e.svc.ResellerTotals(ctx, []uuid.UUID{a, b, idle}, time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got := map[uuid.UUID]ResellerTotal{}
	for _, r := range rows {
		got[r.UserID] = r
	}
	if len(rows) != 2 {
		t.Fatalf("只有 a、b 有分销单，应出 2 行，got %d: %+v", len(rows), rows)
	}
	ta := got[a]
	if ta.Opened != 3 || ta.Renewed != 1 || ta.SinceOpened != 2 || ta.SinceRenewed != 1 {
		t.Fatalf("a 的份数: %+v", ta)
	}
	mustEq(t, "a 累计花费", ta.Spent, dec("96.00"))
	mustEq(t, "a 累计退回", ta.Refunded, dec("24.00"))
	mustEq(t, "a 这一段花费", ta.SinceSpent, dec("72.00"))
	mustEq(t, "a 这一段退回", ta.SinceRefunded, dec("24.00"))
	tb := got[b]
	if tb.Opened != 1 || tb.Renewed != 0 || tb.SinceOpened != 1 {
		t.Fatalf("b 的份数: %+v", tb)
	}
	mustEq(t, "b 累计花费", tb.Spent, dec("40.00"))
	mustEq(t, "b 累计退回", tb.Refunded, dec("0.00"))
	mustEq(t, "b 这一段花费", tb.SinceSpent, dec("40.00"))

	if none, err := e.svc.ResellerTotals(ctx, nil, time.Now()); err != nil || len(none) != 0 {
		t.Fatalf("没给人应为空: %+v %v", none, err)
	}
}
