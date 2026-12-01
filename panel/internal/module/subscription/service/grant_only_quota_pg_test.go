package service

import (
	"testing"

	"github.com/google/uuid"
)

// TestGrantOnlyFrozenQuotaPG：订阅过期后只靠独立节点授权保活时，流量按冻住的最后一期算（用户 12-01 定）：
// 扣量落到那一行（过期后配额不再滚动，本期窗口里没有行），用到 0 就出名单；还有余量的照常在名单；拉取展示同一行。
func TestGrantOnlyFrozenQuotaPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx, quotaSpec{MetricTraffic, PeriodCycle, i64(100 * gib)})
	admin := adminCtx(ctx, newUser(t, e, ctx))
	node := grantNode(t, e, ctx, gn, "own-node")

	// expiredWithGrant 开一份订阅、绑上长期授权，再让订阅与配额行都过期两天（过了滚动空窗的宽限），已用 consumed
	expiredWithGrant := func(consumed int64) (uuid.UUID, int64) {
		t.Helper()
		u := newUser(t, e, ctx)
		sub := provision(t, e, ctx, u, plan, ver, "")
		if _, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: node, UserID: u}); err != nil {
			t.Fatal(err)
		}
		e.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '32 days',
			current_period_end = now() - interval '2 days' WHERE id = ?`, sub.ID)
		e.exec(t, ctx, `UPDATE quota_balances SET period_start = now() - interval '32 days', period_end = now() - interval '2 days'
			WHERE subscription_id = ?`, sub.ID)
		setConsumed(t, e, ctx, sub.ID, MetricTraffic, PeriodCycle, consumed)
		uid, _, _ := subNodeFields(t, e, ctx, sub.ID)
		return sub.ID, uid
	}
	consumedOf := func(subID uuid.UUID) int64 {
		t.Helper()
		var n int64
		if err := e.row(ctx, `SELECT consumed FROM quota_balances WHERE subscription_id = ? AND metric = ? AND period = ?`,
			subID, MetricTraffic, PeriodCycle).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	serving := func() map[uuid.UUID]ServingSubscription {
		t.Helper()
		list, err := e.svc.ServingSubscriptions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return servingByID(list)
	}

	nearlyOut, uidOut := expiredWithGrant(99 * gib)
	plenty, uidLeft := expiredWithGrant(10 * gib)
	before := serving()
	for _, id := range []uuid.UUID{nearlyOut, plenty} {
		if r, ok := before[id]; !ok || !r.GrantOnly {
			t.Fatalf("过期但有余量、绑着授权的订阅应以 GrantOnly 在名单：%s %+v %v", id, r, ok)
		}
	}

	chargeOK(t, e, ctx, TrafficCharge{UID: uidOut, Bytes: gib}, TrafficCharge{UID: uidLeft, Bytes: gib})
	if got := consumedOf(nearlyOut); got != 100*gib {
		t.Fatalf("过期后的扣量应落到冻住的最后一期：consumed = %d，应为 %d", got, 100*gib)
	}
	if got := consumedOf(plenty); got != 11*gib {
		t.Fatalf("还有余量的一份 consumed = %d，应为 %d", got, 11*gib)
	}

	after := serving()
	if _, ok := after[nearlyOut]; ok {
		t.Fatal("过期后最后一期用到 0，应出名单")
	}
	if r, ok := after[plenty]; !ok || !r.GrantOnly {
		t.Fatalf("过期后最后一期还有余量，应照常以 GrantOnly 在名单：%+v %v", r, ok)
	}

	// 拉取展示同一行：总量与已用量是冻住的那一期
	var hash []byte
	if err := e.row(ctx, `SELECT token_hash FROM subscription_credentials WHERE subscription_id = ? AND status = 'active'`,
		plenty).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	row, found, err := e.svc.repo.PullByTokenHash(ctx, hash, e.svc.clock())
	if err != nil || !found {
		t.Fatalf("按令牌哈希读: found=%v err=%v", found, err)
	}
	if row.TrafficLimit == nil || *row.TrafficLimit != 100*gib || row.TrafficConsumed == nil || *row.TrafficConsumed != 11*gib {
		t.Fatalf("拉取应展示冻住的最后一期，得 limit=%v consumed=%v", row.TrafficLimit, row.TrafficConsumed)
	}
}
