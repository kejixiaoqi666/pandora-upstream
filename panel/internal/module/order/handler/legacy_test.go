package handler

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/order/service"
)

func legacyView() service.LegacyOrderView {
	plan := "年卡"
	return service.LegacyOrderView{
		ID: uuid.New(), TradeNo: "2025090700001", Kind: "renewal", Status: "completed", PlanName: &plan, Period: "yearly",
		TotalAmount: decimal.RequireFromString("99.00"), CommissionAmount: decimal.RequireFromString("9.90"),
		CreatedAt: time.Date(2025, 9, 7, 4, 30, 0, 0, time.UTC), UserID: uuid.New(), UserEmail: "a@example.test",
	}
}

// 用户端历史订单：金额是分，不带用户信息；筛选与分页原样交给 service，用户端不收 q。
func TestMyLegacyOrdersShape(t *testing.T) {
	var got service.LegacyFilter
	f := &fakeSvc{myLegacy: func(lf service.LegacyFilter) (service.LegacyOrderList, error) {
		got = lf
		return service.LegacyOrderList{Orders: []service.LegacyOrderView{legacyView()}, Total: 1}, nil
	}}
	w := do(newEngine(f, false, nil), http.MethodGet, "/v1/legacy-orders?status=completed&limit=5&q=zzz", "")
	mustStatus(t, w, http.StatusOK)
	if len(got.Statuses) != 1 || got.Limit != 5 || got.Q != "" {
		t.Fatalf("筛选 %+v", got)
	}
	m := obj(t, w)
	row := m["orders"].([]any)[0].(map[string]any)
	if num(t, row, "total_amount") != 9900 || num(t, row, "commission_amount") != 990 || row["period"] != "yearly" {
		t.Fatalf("行 %v", row)
	}
	mustAbsent(t, row, "user_id", "user_email")
}

// 后台历史订单：带用户 id 与邮箱，q 交给 service。
func TestAdminLegacyOrdersShape(t *testing.T) {
	var got service.LegacyFilter
	f := &fakeSvc{adminLegacy: func(lf service.LegacyFilter) (service.LegacyOrderList, error) {
		got = lf
		return service.LegacyOrderList{Orders: []service.LegacyOrderView{legacyView()}, Total: 1}, nil
	}}
	w := do(newEngine(f, true, nil), http.MethodGet, "/v1/legacy-orders?q=2025", "")
	mustStatus(t, w, http.StatusOK)
	if got.Q != "2025" {
		t.Fatalf("筛选 %+v", got)
	}
	row := obj(t, w)["orders"].([]any)[0].(map[string]any)
	if row["user_email"] != "a@example.test" || row["user_id"] == "" {
		t.Fatalf("行 %v", row)
	}
	if got.UserID != nil {
		t.Fatalf("没给 user_id 不该按用户筛 %v", got.UserID)
	}
}

// 后台按用户筛（用户详情「历史订单」页签）：合法 uuid 原样交给 service，乱填 422 fields.user_id 且不调 service；用户端不认这个参数。
func TestAdminLegacyOrdersByUser(t *testing.T) {
	var got service.LegacyFilter
	calls := 0
	f := &fakeSvc{adminLegacy: func(lf service.LegacyFilter) (service.LegacyOrderList, error) {
		got, calls = lf, calls+1
		return service.LegacyOrderList{Orders: []service.LegacyOrderView{}, Total: 0}, nil
	}}
	id := uuid.New()
	w := do(newEngine(f, true, nil), http.MethodGet, "/v1/legacy-orders?user_id="+id.String()+"&limit=20&offset=20", "")
	mustStatus(t, w, http.StatusOK)
	if got.UserID == nil || *got.UserID != id || got.Limit != 20 || got.Offset != 20 {
		t.Fatalf("筛选 %+v", got)
	}
	for _, bad := range []string{"x", "123", id.String() + "0"} {
		w := do(newEngine(f, true, nil), http.MethodGet, "/v1/legacy-orders?user_id="+bad, "")
		mustStatus(t, w, http.StatusUnprocessableEntity)
		if fields, _ := obj(t, w)["error"].(map[string]any)["fields"].(map[string]any); fields["user_id"] == nil {
			t.Fatalf("%q 应标在 user_id 上: %s", bad, w.Body.String())
		}
	}
	if calls != 1 {
		t.Fatalf("乱填的 user_id 不该调 service，调了 %d 次", calls)
	}

	var mine service.LegacyFilter
	pf := &fakeSvc{myLegacy: func(lf service.LegacyFilter) (service.LegacyOrderList, error) {
		mine = lf
		return service.LegacyOrderList{Orders: []service.LegacyOrderView{}, Total: 0}, nil
	}}
	mustStatus(t, do(newEngine(pf, false, nil), http.MethodGet, "/v1/legacy-orders?user_id="+id.String(), ""), http.StatusOK)
	if mine.UserID != nil {
		t.Fatalf("用户端不该收 user_id %v", mine.UserID)
	}
}
