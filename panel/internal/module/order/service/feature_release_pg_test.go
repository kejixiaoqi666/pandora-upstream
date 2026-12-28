package service

import (
	"context"
	"testing"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// fakeSwitches 是开关的替身：on 里为真的开关码全站打开；全站关着时只对 allow 名单里的账号开。
type fakeSwitches struct {
	on    map[string]bool
	allow map[string]uuid.UUID
}

func (f *fakeSwitches) SwitchEnabledFor(_ context.Context, code string, userID uuid.UUID) (bool, error) {
	return f.on[code] || (userID != uuid.Nil && f.allow[code] == userID), nil
}

// TestNodeShopReleaseSwitch：独立节点的发布开关关着时用户端列表为空、报价与建单 503、不落订单；
// 只打开别的开关不算；打开自己的才卖。
func TestNodeShopReleaseSwitch(t *testing.T) {
	e, ctx := newEnv(t)
	cat := nodeShopEnv(t, e)
	node := e.mkNode(t, ctx, "日本专线")
	e.mustExec(t, ctx, `UPDATE nodes SET allow_standalone_sale = true WHERE id = ?`, node)
	planID, versionID, planPrice := e.mkPlan(t, ctx, 3000, "month")
	prod, err := cat.CreateNodeProduct(ctx, catalogsvc.NodeProductInput{
		PlanID: planID, NodeID: node, Name: "日本专线", AllowNew: true, AllowRenewal: true,
		Prices: []catalogsvc.NodePriceInput{{Interval: "month", IntervalCount: 1, Amount: dec("10")}},
	})
	if err != nil {
		t.Fatal(err)
	}
	user := e.mkUser(t, ctx)
	e.provision(t, ctx, user, planID, versionID, planPrice, 3000)
	uctx := asUser(ctx, user)

	// 加油包的开关开着、独立节点的关着
	sw := &fakeSwitches{on: map[string]bool{settingssvc.SwitchReleaseTrafficBoost: true}}
	e.svc.UseSwitches(sw)
	items, err := e.svc.NodeShop(uctx)
	if err != nil || len(items) != 0 {
		t.Fatalf("开关关着列表应为空，得到 %d 项 %v", len(items), err)
	}
	if _, err := e.svc.Quote(uctx, QuoteInput{Action: QuoteNode, NodeProductID: &prod.ID}); codeOf(err) != errs.Unavailable {
		t.Fatalf("开关关着报价应 503，得到 %v", err)
	}
	if _, err := e.svc.CreateNodeOrder(uctx, NodeOrderInput{PriceID: prod.Prices[0].ID}); codeOf(err) != errs.Unavailable {
		t.Fatalf("开关关着建单应 503，得到 %v", err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM orders WHERE user_id = ?`, user); n != 0 {
		t.Fatalf("开关关着不该落订单，落了 %d 张", n)
	}

	// 全站关着、名单里是别人：照样不卖
	sw.allow = map[string]uuid.UUID{settingssvc.SwitchReleaseNodeShop: e.mkUser(t, ctx)}
	if items, err = e.svc.NodeShop(uctx); err != nil || len(items) != 0 {
		t.Fatalf("名单里是别人时列表应为空，得到 %d 项 %v", len(items), err)
	}
	// 全站关着、名单里有他：列表、报价、建单都按买家放行
	sw.allow[settingssvc.SwitchReleaseNodeShop] = user
	if items, err = e.svc.NodeShop(uctx); err != nil || len(items) != 1 {
		t.Fatalf("名单里的账号应列出商品，得到 %d 项 %v", len(items), err)
	}
	res, err := e.svc.Quote(uctx, QuoteInput{Action: QuoteNode, NodeProductID: &prod.ID})
	if err != nil || len(res.Quotes) != 1 {
		t.Fatalf("名单里的账号应有一条报价，得到 %+v %v", res, err)
	}
	c, err := e.svc.CreateNodeOrder(uctx, NodeOrderInput{PriceID: prod.Prices[0].ID})
	if err != nil || c.Status != StatusPending {
		t.Fatalf("名单里的账号应能建单，得到 %+v %v", c, err)
	}

	// 全站打开：不在名单里的也能看到
	sw.allow = nil
	sw.on[settingssvc.SwitchReleaseNodeShop] = true
	if items, err = e.svc.NodeShop(uctx); err != nil || len(items) != 1 {
		t.Fatalf("开关打开应列出商品，得到 %d 项 %v", len(items), err)
	}

	// 全站停售只挡新单，原单还能付款、拿到授权。
	sw.on[settingssvc.SwitchReleaseNodeShop] = false
	code := payCode()
	e.mkPayProvider(t, ctx, code)
	e.payAndNotify(t, ctx, user, c.OrderID, code, "node-"+randHex(8))
	if end, _ := grantEnd(t, e, ctx, user); end == nil {
		t.Fatal("停售前下的单付款后没有生效的节点授权")
	}
}

// TestBoostReleaseSwitch：流量加油包的发布开关关着时报价为空（与不卖同形）、建单 503、不落订单；打开自己的才卖。
func TestBoostReleaseSwitch(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	sub, planID, _, _ := e.liveSub(t, ctx, user, 3000)
	e.addBoost(t, ctx, planID, 10*gib, 500)
	uctx := asUser(ctx, user)

	// 独立节点的开关开着、加油包的关着
	sw := &fakeSwitches{on: map[string]bool{settingssvc.SwitchReleaseNodeShop: true}}
	e.svc.UseSwitches(sw)
	res, err := e.svc.Quote(uctx, QuoteInput{Action: QuoteBoost, SubscriptionID: &sub.ID})
	if err != nil || len(res.Quotes) != 0 {
		t.Fatalf("开关关着报价应为空，得到 %+v %v", res, err)
	}
	if _, err := e.svc.CreateBoostOrder(uctx, BoostOrderInput{SubscriptionID: sub.ID, BoostBytes: 10 * gib}); codeOf(err) != errs.Unavailable {
		t.Fatalf("开关关着建单应 503，得到 %v", err)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM orders WHERE user_id = ? AND kind = ?`, user, KindBoost); n != 0 {
		t.Fatalf("开关关着不该落加油包订单，落了 %d 张", n)
	}

	// 全站关着、名单里是别人：照样不卖
	sw.allow = map[string]uuid.UUID{settingssvc.SwitchReleaseTrafficBoost: e.mkUser(t, ctx)}
	if res, err = e.svc.Quote(uctx, QuoteInput{Action: QuoteBoost, SubscriptionID: &sub.ID}); err != nil || len(res.Quotes) != 0 {
		t.Fatalf("名单里是别人时报价应为空，得到 %+v %v", res, err)
	}
	// 全站关着、名单里有他：报价与建单按买家放行
	sw.allow[settingssvc.SwitchReleaseTrafficBoost] = user
	if res, err = e.svc.Quote(uctx, QuoteInput{Action: QuoteBoost, SubscriptionID: &sub.ID}); err != nil || len(res.Quotes) != 1 {
		t.Fatalf("名单里的账号应有一档报价，得到 %+v %v", res, err)
	}
	c, err := e.svc.CreateBoostOrder(uctx, BoostOrderInput{SubscriptionID: sub.ID, BoostBytes: 10 * gib})
	if err != nil || c.Status != StatusPending {
		t.Fatalf("名单里的账号应能建单，得到 %+v %v", c, err)
	}

	// 名单移除后仍能付原单，再买被拒，已到账的流量不变。
	sw.allow = nil
	code := payCode()
	e.mkPayProvider(t, ctx, code)
	e.payAndNotify(t, ctx, user, c.OrderID, code, "boost-"+randHex(8))
	if _, err := e.svc.CreateBoostOrder(uctx, BoostOrderInput{SubscriptionID: sub.ID, BoostBytes: 10 * gib}); codeOf(err) != errs.Unavailable {
		t.Fatalf("停售后再买应 503，得到 %v", err)
	}
	if got := e.bonusTraffic(t, ctx, sub.ID); got != 10*gib {
		t.Fatalf("停售前下的单付款后应到账 10 GiB，得到 %d 字节", got)
	}
}
