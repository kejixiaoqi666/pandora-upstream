package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

func TestSalesInsightFoldsPlansAndBucketsExpiry(t *testing.T) {
	e := newTestEnv()
	ctx := context.Background()
	d := func(s string) decimal.Decimal { return decimal.RequireFromString(s) }

	plans := make([]ordersvc.PlanSales, 8)
	for i := range plans {
		plans[i] = ordersvc.PlanSales{PlanID: uuid.New(), Name: "套餐", Amount: d("10"), Orders: 1}
	}
	e.ports.sales = ordersvc.SalesBreakdown{
		Kinds: []ordersvc.KindSales{{Kind: "new", Amount: d("30"), Orders: 3}, {Kind: "renewal", Amount: d("50"), Orders: 5}},
		Plans: plans,
	}

	paid, unpaid, later, orphan, owner := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	e.ports.expiring = []subsvc.ExpiringSubscription{
		{ID: paid, PeriodEnd: testNow.Add(2 * 24 * time.Hour)},
		{ID: unpaid, PeriodEnd: testNow.Add(5 * 24 * time.Hour)},
		{ID: later, PeriodEnd: testNow.Add(20 * 24 * time.Hour)},
		{ID: orphan, PeriodEnd: testNow.Add(25 * 24 * time.Hour)},
	}
	// unpaid 在面板里没有付费订单，但所有者在旧系统有一笔 50；orphan 两边都没有
	e.ports.owners = map[uuid.UUID]uuid.UUID{unpaid: owner}
	e.ports.legacyPaid = map[uuid.UUID]decimal.Decimal{owner: d("50")}
	e.ports.lastPaid = map[uuid.UUID]decimal.Decimal{paid: d("30"), later: d("100")}

	got, err := e.svc.SalesInsight(ctx, 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Plans) != salesTopPlans+1 || got.Plans[salesTopPlans].Name != "其它套餐" || !got.Plans[salesTopPlans].Amount.Equal(d("20")) || got.Plans[salesTopPlans].Orders != 2 {
		t.Fatalf("套餐拆分应单列前 %d 个、其余并进「其它套餐」: %+v", salesTopPlans, got.Plans)
	}
	if len(got.Kinds) != 2 || got.Kinds[1].Kind != "renewal" {
		t.Fatalf("kinds: %+v", got.Kinds)
	}
	want := []ExpiringBucket{
		{WithinDays: 3, Count: 1, Estimate: d("30"), NoHistory: 0},
		{WithinDays: 7, Count: 2, Estimate: d("80"), NoHistory: 0},
		{WithinDays: 30, Count: 4, Estimate: d("180"), NoHistory: 1},
	}
	for i, w := range want {
		g := got.Expiring[i]
		if g.WithinDays != w.WithinDays || g.Count != w.Count || !g.Estimate.Equal(w.Estimate) || g.NoHistory != w.NoHistory {
			t.Fatalf("expiring[%d] 要 %+v 得 %+v", i, w, g)
		}
	}
}

func TestSalesInsightEmpty(t *testing.T) {
	e := newTestEnv()
	got, err := e.svc.SalesInsight(context.Background(), 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Kinds) != 0 || len(got.Plans) != 0 || len(got.Expiring) != 3 || got.Expiring[2].Count != 0 {
		t.Fatalf("空数据应给空列表与三档 0: %+v", got)
	}
}

// 到期前瞻的订阅 id 分批交给 order 与 subscription（GORM 把 IN ? 展开成逐个参数，一次全交超过 65535 会报错），结果合并；
// 同一用户的几份订阅只查一次旧订单。
func TestSalesInsightChunksExpiringIDs(t *testing.T) {
	e := newTestEnv()
	d := func(s string) decimal.Decimal { return decimal.RequireFromString(s) }
	n := ownerChunk + 1
	owner := uuid.New()
	e.ports.expiring = make([]subsvc.ExpiringSubscription, n)
	for i := range e.ports.expiring {
		id := uuid.New()
		e.ports.expiring[i] = subsvc.ExpiringSubscription{ID: id, PeriodEnd: testNow.Add(24 * time.Hour)}
		e.ports.owners[id] = owner
	}
	// 第一批和最后一批各有一份面板里付过费的，其余都靠同一个用户的旧订单估
	first, last := e.ports.expiring[0].ID, e.ports.expiring[n-1].ID
	e.ports.lastPaid = map[uuid.UUID]decimal.Decimal{first: d("10"), last: d("20")}
	e.ports.legacyPaid = map[uuid.UUID]decimal.Decimal{owner: d("1")}

	got, err := e.svc.SalesInsight(context.Background(), 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.ports.paidBatches) != 2 || e.ports.paidBatches[0] != ownerChunk || e.ports.paidBatches[1] != 1 {
		t.Fatalf("LastPaidAmounts 应按 %d 个一批: %v", ownerChunk, e.ports.paidBatches)
	}
	if len(e.ports.ownerBatches) != 1 || e.ports.ownerBatches[0] != n-2 {
		t.Fatalf("OwnersBySubscription 只该查没有付费记录的 %d 份: %v", n-2, e.ports.ownerBatches)
	}
	if len(e.ports.legacyIDs) != 1 || len(e.ports.legacyIDs[0]) != 1 || e.ports.legacyIDs[0][0] != owner {
		t.Fatalf("旧订单应按去重后的用户查一次: %v", e.ports.legacyIDs)
	}
	b := got.Expiring[0]
	if b.Count != int64(n) || b.NoHistory != 0 || !b.Estimate.Equal(d("30").Add(decimal.NewFromInt(int64(n-2)))) {
		t.Fatalf("两批的结果都该算进去: %+v", b)
	}
}
