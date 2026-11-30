package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/catalog/service"
)

// fakeProducts 只实现商品的四个方法，其余继承 fakeSvc（被调到会 panic）。
type fakeProducts struct {
	fakeSvc
	list     []service.NodeProduct
	createIn service.NodeProductInput
	patchID  uuid.UUID
	patchIn  service.NodeProductPatch
}

func (f *fakeProducts) ListNodeProducts(context.Context) ([]service.NodeProduct, error) {
	return f.list, nil
}

func (f *fakeProducts) CreateNodeProduct(_ context.Context, in service.NodeProductInput) (service.NodeProduct, error) {
	f.createIn = in
	return service.NodeProduct{ID: uuid.New(), Prices: []service.NodeProductPrice{}}, nil
}

func (f *fakeProducts) UpdateNodeProduct(_ context.Context, id uuid.UUID, in service.NodeProductPatch) (service.NodeProduct, error) {
	f.patchID, f.patchIn = id, in
	return service.NodeProduct{ID: id, Prices: []service.NodeProductPrice{}}, nil
}

func (f *fakeProducts) ArchiveNodeProduct(context.Context, uuid.UUID, int64) (service.NodeProduct, error) {
	panic("ArchiveNodeProduct")
}

// TestNodeProductsJSON：商品列表的 JSON 键与金额（分）沿用迁移前的形状。
func TestNodeProductsJSON(t *testing.T) {
	plan := mustUUID("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa")
	f := &fakeProducts{list: []service.NodeProduct{{
		ID: mustUUID("11111111-1111-4111-8111-111111111111"), PlanID: &plan, NodeID: mustUUID("22222222-2222-4222-8222-222222222222"),
		NodeName: "日本", NodeLive: true, Name: "日本专线", Status: service.NodeProductActive, AllowNew: true, AllowRenewal: true,
		SortOrder: 3, RowVersion: 2, CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		Prices: []service.NodeProductPrice{{ID: mustUUID("33333333-3333-4333-8333-333333333333"), Interval: "month", IntervalCount: 1,
			Amount: decimal.RequireFromString("10.50"), Status: service.NodeProductActive}},
	}}}
	w := doJSON(newAdminEngine(New(f), nil), http.MethodGet, "/v1/node-products", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	var got struct {
		Products []map[string]any `json:"products"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Products) != 1 {
		t.Fatalf("响应 %s %v", w.Body, err)
	}
	p := got.Products[0]
	for _, k := range []string{"plan_id", "id", "node_id", "node_name", "node_live", "name", "description", "status",
		"allow_new_purchase", "allow_renewal", "sort_order", "row_version", "created_at", "prices"} {
		if _, ok := p[k]; !ok {
			t.Fatalf("缺键 %s：%v", k, p)
		}
	}
	price := p["prices"].([]any)[0].(map[string]any)
	if price["amount"] != float64(1050) || price["interval"] != "month" || price["status"] != "active" {
		t.Fatalf("价格 %v", price)
	}
}

// TestNodeProductRequests：套餐必填与格式、价格按分换算、路径 id 不对回 404。
func TestNodeProductRequests(t *testing.T) {
	f := &fakeProducts{}
	e := newAdminEngine(New(f), nil)
	node := uuid.New()
	// 不挂套餐合法（2026-11-21 起）：买家有任意生效的订阅套餐即可买，传给 service 的 PlanID 是零值
	if w := doJSON(e, http.MethodPost, "/v1/node-products", `{"node_id":"`+node.String()+`","name":"x"}`); w.Code != http.StatusCreated {
		t.Fatalf("不挂套餐应 201，得 %d %s", w.Code, w.Body)
	}
	if f.createIn.PlanID != uuid.Nil {
		t.Fatalf("不挂套餐时 PlanID 应为零值，得 %v", f.createIn.PlanID)
	}
	if w := doJSON(e, http.MethodPost, "/v1/node-products", `{"plan_id":"bad","node_id":"`+node.String()+`"}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("套餐格式不对应 422，得 %d", w.Code)
	}
	plan := uuid.New()
	body := `{"plan_id":"` + plan.String() + `","node_id":"` + node.String() + `","name":"x","allow_renewal":false,` +
		`"prices":[{"interval":"month","interval_count":3,"amount":2700}]}`
	if w := doJSON(e, http.MethodPost, "/v1/node-products", body); w.Code != http.StatusCreated {
		t.Fatalf("新建 %d %s", w.Code, w.Body)
	}
	in := f.createIn
	if in.PlanID != plan || in.NodeID != node || !in.AllowNew || in.AllowRenewal || len(in.Prices) != 1 || !in.Prices[0].Amount.Equal(decimal.RequireFromString("27")) {
		t.Fatalf("入参 %+v", in)
	}
	if w := doJSON(e, http.MethodPatch, "/v1/node-products/not-a-uuid", `{"row_version":1}`); w.Code != http.StatusNotFound {
		t.Fatalf("路径 id 不对应 404，得 %d", w.Code)
	}
	id := uuid.New()
	if w := doJSON(e, http.MethodPatch, "/v1/node-products/"+id.String(), `{"row_version":4,"prices":[]}`); w.Code != http.StatusOK {
		t.Fatalf("修改 %d %s", w.Code, w.Body)
	}
	if f.patchID != id || f.patchIn.RowVersion != 4 || f.patchIn.Prices == nil || len(*f.patchIn.Prices) != 0 {
		t.Fatalf("修改入参 %+v", f.patchIn)
	}
}
