package service

import (
	"errors"
	"testing"
	"time"

	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 订单转换表里的状态、筛选用的状态集合都与库里 orders 的 status CHECK 一致（两边改了一边，这里变红）。
func TestOrderStatusCheckMatchesGo(t *testing.T) {
	d := testkit.DB(t)
	testkit.AssertCheckValues(t, d, "orders", "status", testkit.TransitionStates(orderTransitions))
	testkit.AssertCheckValues(t, d, "orders", "status", FilterStatuses)
}

// 状态只经转换表写：非法转换（待付直接履约）回 ErrStateChanged、不写库；
// 手里的订单已过时（库里已被并发改走）同样回 ErrStateChanged，库里保持别处写的状态。
func TestMoveOrderRejectsIllegalAndStale(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	planID, _, priceID := e.mkPlan(t, ctx, 2000, "month")
	c := e.buyNew(t, ctx, user, planID, priceID, Checkout{})
	pending := e.order(t, ctx, c.OrderID)
	if pending.Status != StatusPending {
		t.Fatalf("前置：应是待付，得到 %s", pending.Status)
	}
	now := time.Now().UTC()

	if _, err := e.svc.fulfil(ctx, pending, now, subsvc.Actor{Kind: subsvc.ActorSystem}); !errors.Is(err, ErrStateChanged) {
		t.Fatalf("待付直接履约应回 ErrStateChanged：%v", err)
	}
	if err := e.svc.moveOrder(ctx, pending, StatusFulfilled, map[string]any{"fulfilled_at": now}); !errors.Is(err, ErrStateChanged) {
		t.Fatalf("待付 → fulfilled 应回 ErrStateChanged：%v", err)
	}
	if got := e.order(t, ctx, c.OrderID).Status; got != StatusPending {
		t.Fatalf("非法转换不该写库，状态成了 %s", got)
	}

	if _, err := e.svc.markPaid(ctx, pending, now); err != nil {
		t.Fatalf("待付 → paid：%v", err)
	}
	if err := e.svc.moveOrder(ctx, pending, StatusExpired, map[string]any{"expired_at": now}); !errors.Is(err, ErrStateChanged) {
		t.Fatalf("过时的待付再超时应回 ErrStateChanged：%v", err)
	}
	if got := e.order(t, ctx, c.OrderID).Status; got != StatusPaid {
		t.Fatalf("过时写入不该覆盖，状态成了 %s", got)
	}
}
