package handler

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/order/service"
)

type fakeNodeShop struct {
	fakeSvc
	items []service.NodeShopItem
}

func (f *fakeNodeShop) NodeShop(context.Context) ([]service.NodeShopItem, error) { return f.items, nil }

// TestNodeShopShape：用户端商品列表沿用迁移前的 JSON（金额是分、不回节点名），能买 / 能续按持有情况与开关算，不挂下单开关。
func TestNodeShopShape(t *testing.T) {
	until := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	bound, target := uuid.New(), uuid.New()
	price := catalogsvc.NodeProductPrice{ID: uuid.New(), Interval: "month", IntervalCount: 1, Amount: decimal.RequireFromString("10")}
	f := &fakeNodeShop{items: []service.NodeShopItem{
		{NodeProduct: catalogsvc.NodeProduct{ID: uuid.New(), Name: "新买", NodeName: "内部名", AllowNew: true, Prices: []catalogsvc.NodeProductPrice{price}},
			BindTargets: []uuid.UUID{target}},
		{NodeProduct: catalogsvc.NodeProduct{ID: uuid.New(), Name: "续费", AllowRenewal: true, Prices: []catalogsvc.NodeProductPrice{price}},
			Held: true, HeldUntil: &until, BoundSubscription: &bound, BindTargets: []uuid.UUID{}},
		{NodeProduct: catalogsvc.NodeProduct{ID: uuid.New(), Name: "长期", AllowNew: true, AllowRenewal: true, Prices: []catalogsvc.NodeProductPrice{price}},
			Held: true, BindTargets: []uuid.UUID{}},
	}}
	rec := &kitRec{}
	w := do(newEngine(f, false, rec), http.MethodGet, "/v1/me/node-shop", "")
	mustStatus(t, w, http.StatusOK)
	if len(rec.switches) != 0 || len(rec.scopes) != 0 {
		t.Fatalf("商品列表不该挂开关与幂等：%+v", rec)
	}
	items := obj(t, w)["items"].([]any)
	buy, renew, forever := items[0].(map[string]any), items[1].(map[string]any), items[2].(map[string]any)
	if buy["can_buy"] != true || buy["can_renew"] != false || buy["bound_subscription_id"] != nil || buy["bind_targets"].([]any)[0] != target.String() {
		t.Fatalf("新买 %v", buy)
	}
	mustAbsent(t, buy, "node_name", "node_id")
	if num(t, buy["prices"].([]any)[0].(map[string]any), "amount") != 1000 {
		t.Fatalf("价格 %v", buy["prices"])
	}
	if renew["can_buy"] != false || renew["can_renew"] != true || renew["bound_subscription_id"] != bound.String() || renew["held_until"] == nil {
		t.Fatalf("续费 %v", renew)
	}
	if forever["can_buy"] != false || forever["can_renew"] != false || forever["held"] != true {
		t.Fatalf("长期有效 %v", forever)
	}
}
