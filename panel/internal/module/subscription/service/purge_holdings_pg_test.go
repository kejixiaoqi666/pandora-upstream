package service

import (
	"testing"
	"time"

	"github.com/google/uuid"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
)

// TestPurgeHoldingsPG：挡着彻底删除的分销订阅与付费节点授权（协调线程 12-01 定）。
// 只算还在生效的分销订阅（待激活的也算）与有购买单、还有效的授权；自己用的订阅、后台送的、已到期、已收回的都不算。
func TestPurgeHoldingsPG(t *testing.T) {
	e, ctx, gn := newGrantEnv(t)
	plan, ver := newPlan(t, e, ctx)
	u := newUser(t, e, ctx)
	admin := adminCtx(ctx, newUser(t, e, ctx))

	own := provision(t, e, ctx, u, plan, ver, "自己用")
	soldLive := provision(t, e, ctx, u, plan, ver, "卖出-生效")
	soldPending := provision(t, e, ctx, u, plan, ver, "卖出-待激活")
	soldGone := provision(t, e, ctx, u, plan, ver, "卖出-过期")
	e.exec(t, ctx, `UPDATE subscriptions SET reseller = true WHERE id IN (?, ?, ?)`, soldLive.ID, soldPending.ID, soldGone.ID)
	e.exec(t, ctx, `UPDATE subscriptions SET activation_pending = true, current_period_start = now() - interval '40 day', current_period_end = now() - interval '1 day' WHERE id = ?`, soldPending.ID)
	e.exec(t, ctx, `UPDATE subscriptions SET status = 'expired', current_period_start = now() - interval '40 day', current_period_end = now() - interval '1 day' WHERE id = ?`, soldGone.ID)

	exp := time.Now().Add(10 * 24 * time.Hour)
	grant := func(name string, orderID *uuid.UUID) uuid.UUID {
		g, err := e.svc.CreateNodeGrant(admin, NodeGrantInput{NodeID: grantNode(t, e, ctx, gn, name), UserID: u, ExpiresAt: &exp})
		if err != nil {
			t.Fatal(err)
		}
		if orderID != nil {
			e.exec(t, ctx, `UPDATE node_grants SET order_id = ? WHERE id = ?`, *orderID, g.ID)
		}
		return g.ID
	}
	paid := uuid.New()
	grant("付费", &paid)
	grant("后台送的", nil)
	expired := grant("付费-已到期", &paid)
	e.exec(t, ctx, `UPDATE node_grants SET expires_at = now() - interval '1 hour' WHERE id = ?`, expired)
	revoked := grant("付费-已收回", &paid)
	e.exec(t, ctx, `UPDATE node_grants SET status = 'revoked', revoked_at = now() WHERE id = ?`, revoked)

	got, err := e.svc.PurgeHoldings(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if want := (identitysvc.PurgeHoldings{ResellerSubscriptions: 2, PaidNodeGrants: 1}); got != want {
		t.Fatalf("持有 %+v，期望 %+v（自己用的那份 %s 不算）", got, want, own.ID)
	}
	if got, err := e.svc.PurgeHoldings(ctx, newUser(t, e, ctx)); err != nil || got != (identitysvc.PurgeHoldings{}) {
		t.Fatalf("什么都没有的人 %+v %v", got, err)
	}
}
