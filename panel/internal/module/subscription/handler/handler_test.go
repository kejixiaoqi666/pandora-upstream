package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// fakeSvc 只实现用例用到的方法；其余走嵌入的 nil 接口，被调到会 panic。
type fakeSvc struct {
	Service
	mine        service.MySubscriptions
	renameID    uuid.UUID
	copiedID    uuid.UUID
	renameLabel *string
	extendDays  int
	extendOut   service.AdminExtendResult
	grantBytes  int64
	grantOut    service.AdminTrafficGrantResult
	// adjust 是 AdminAdjust 收到的表单项
	adjust *service.AdminAdjustment
}

func (f *fakeSvc) AdminAdjust(_ context.Context, _ uuid.UUID, a service.AdminAdjustment) ([]string, error) {
	f.adjust = &a
	return nil, nil
}

func (f *fakeSvc) MySubscriptions(context.Context) (service.MySubscriptions, error) {
	return f.mine, nil
}

func (f *fakeSvc) SetMyLabel(_ context.Context, id uuid.UUID, label *string) (service.LabelResult, error) {
	f.renameID, f.renameLabel = id, label
	return service.LabelResult{Label: label, ClientName: "Pandora · 基础版"}, nil
}

func (f *fakeSvc) NoteLinkCopied(_ context.Context, id uuid.UUID) error {
	f.copiedID = id
	return nil
}

func (f *fakeSvc) AdminExtend(_ context.Context, id uuid.UUID, days int, _ string) (service.AdminExtendResult, error) {
	f.extendDays = days
	out := f.extendOut
	out.SubscriptionID = id
	return out, nil
}

func (f *fakeSvc) AdminGrantTraffic(_ context.Context, id uuid.UUID, bytes int64, _ string) (service.AdminTrafficGrantResult, error) {
	f.grantBytes = bytes
	out := f.grantOut
	out.SubscriptionID = id
	return out, nil
}

func (f *fakeSvc) AdminSetQuotaLimit(_ context.Context, _ uuid.UUID, _, _ string, _ *int64, _ string) error {
	return nil
}

func newEngine(svc Service, admin bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	pass := func(c *gin.Context) { c.Next() }
	kit := route.Kit{
		RequireAuth: pass,
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	}
	h := New(svc, nil, 0)
	if admin {
		h.RegisterAdmin(e.Group("/v1"), kit)
	} else {
		h.RegisterPublic(e.Group("/v1"), kit)
	}
	return e
}

func do(e *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	return w
}

func decMap(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("json: %v body=%s", err, w.Body.String())
	}
	return got
}

func TestMySubscriptionsShape(t *testing.T) {
	subID, planID, priceID := uuid.New(), uuid.New(), uuid.New()
	end := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	limit := int64(100)
	resetPrice := decimal.RequireFromString("5.00")
	f := &fakeSvc{mine: service.MySubscriptions{
		Subscriptions: []service.MySubscription{{
			Summary: service.Summary{
				Subscription: service.Subscription{
					ID: subID, PlanID: planID, Status: service.StatusActive,
					PeriodStart: end.AddDate(0, -1, 0), PeriodEnd: end,
					Price: service.PriceSnapshot{PriceID: &priceID, Amount: decimal.RequireFromString("12.34"), Interval: "month", IntervalCount: 1},
				},
				State:        service.StateLive,
				PlanName:     "基础版",
				PlanKind:     "subscription",
				TrafficLimit: &limit,
				TrafficBonus: 20,
				TrafficUsed:  3,
				ResetsUsed:   1,
				ResetPrice:   &resetPrice,
				Quotas:       []service.Quota{{Metric: service.MetricTraffic, Period: service.PeriodCycle, Limit: &limit, Bonus: 20, Consumed: 3}},
			},
			Renewable:    true,
			Stackable:    false,
			Changeable:   true,
			RenewalPrice: &service.RenewalPrice{ID: priceID, UnitAmount: decimal.RequireFromString("12.34"), BillingInterval: "month", IntervalCount: 1, Available: true},
			ClientName:   "Pandora · 基础版",
		}},
	}}
	w := do(newEngine(f, false), http.MethodGet, "/v1/me/subscriptions", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d body=%s", w.Code, w.Body.String())
	}
	got := decMap(t, w)
	if _, ok := got["unattached_pack_bytes"]; ok {
		t.Fatalf("unexpected unattached_pack_bytes: %v", got)
	}
	subs := got["subscriptions"].([]any)
	s := subs[0].(map[string]any)
	if _, ok := s["currency"]; ok {
		t.Fatalf("unexpected currency: %v", s)
	}
	if s["amount"].(float64) != 1234 || s["price_id"] != priceID.String() || s["state"] != "live" {
		t.Fatalf("sub: %v", s)
	}
	if s["plan_kind"] != "subscription" {
		t.Fatalf("plan_kind: %v", s["plan_kind"])
	}
	if s["bonus_bytes"].(float64) != 20 {
		t.Fatalf("bonus_bytes: %v", s["bonus_bytes"])
	}
	if s["resets_used"].(float64) != 1 {
		t.Fatalf("resets_used: %v", s["resets_used"])
	}
	if s["reset_price"].(float64) != 500 {
		t.Fatalf("reset_price: %v", s["reset_price"])
	}
	if s["stackable"] != false {
		t.Fatalf("stackable: %v", s["stackable"])
	}
	if s["validity_days"] != nil {
		t.Fatalf("validity_days: %v", s["validity_days"])
	}
	rp := s["renewal_price"].(map[string]any)
	if _, ok := rp["currency"]; ok {
		t.Fatalf("unexpected currency in renewal_price: %v", rp)
	}
	if rp["unit_amount"].(float64) != 1234 || rp["available"] != true {
		t.Fatalf("renewal_price: %v", rp)
	}
	q := s["quotas"].([]any)[0].(map[string]any)
	if _, legacy := q["granted_addon"]; legacy || q["limit"].(float64) != 100 {
		t.Fatalf("quota: %v", q)
	}
	if q["bonus_bytes"].(float64) != 20 {
		t.Fatalf("quota bonus_bytes: %v", q)
	}
}

func TestMySubscriptionsEmptyIsArray(t *testing.T) {
	w := do(newEngine(&fakeSvc{}, false), http.MethodGet, "/v1/me/subscriptions", "")
	if !bytes.Contains(w.Body.Bytes(), []byte(`"subscriptions":[]`)) {
		t.Fatalf("body=%s", w.Body.String())
	}
}

func TestRename(t *testing.T) {
	f := &fakeSvc{}
	e := newEngine(f, false)
	if w := do(e, http.MethodPatch, "/v1/me/subscriptions/not-a-uuid", `{"label":"x"}`); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id: %d", w.Code)
	}
	id := uuid.New()
	w := do(e, http.MethodPatch, "/v1/me/subscriptions/"+id.String(), `{"label":null}`)
	if w.Code != http.StatusOK || f.renameID != id || f.renameLabel != nil {
		t.Fatalf("清名: %d %v %v body=%s", w.Code, f.renameID, f.renameLabel, w.Body.String())
	}
	if got := decMap(t, w); got["client_name"] != "Pandora · 基础版" {
		t.Fatalf("body: %v", got)
	}
}

func TestLinkCopied(t *testing.T) {
	f := &fakeSvc{}
	e := newEngine(f, false)
	if w := do(e, http.MethodPost, "/v1/me/subscriptions/not-a-uuid/link-copied", ""); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id: %d", w.Code)
	}
	id := uuid.New()
	if w := do(e, http.MethodPost, "/v1/me/subscriptions/"+id.String()+"/link-copied", ""); w.Code != http.StatusNoContent || f.copiedID != id {
		t.Fatalf("上报: %d %v", w.Code, f.copiedID)
	}
}

func TestAdminGrantTraffic(t *testing.T) {
	uid := uuid.New()
	f := &fakeSvc{grantOut: service.AdminTrafficGrantResult{
		UserID:       uid,
		UserEmail:    "a@example.com",
		GrantedBytes: 1024,
		BonusBytes:   2048,
	}}
	e := newEngine(f, true)
	id := uuid.New()
	if w := do(e, http.MethodPost, "/v1/subscriptions/"+id.String()+"/traffic-pack", `{"bytes":0,"reason":"补偿"}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("流量 0: %d", w.Code)
	}
	w := do(e, http.MethodPost, "/v1/subscriptions/"+id.String()+"/traffic-pack", `{"bytes":1024,"reason":"补偿流量"}`)
	if w.Code != http.StatusOK || f.grantBytes != 1024 {
		t.Fatalf("加流量: %d body=%s", w.Code, w.Body.String())
	}
	got := decMap(t, w)
	if got["subscription_id"] != id.String() || got["user_email"] != "a@example.com" || got["granted_bytes"].(float64) != 1024 || got["bonus_bytes"].(float64) != 2048 {
		t.Fatalf("body: %v", got)
	}
}

func TestAdminExtend(t *testing.T) {
	f := &fakeSvc{extendOut: service.AdminExtendResult{UserEmail: "a@example.com", Days: 7}}
	e := newEngine(f, true)
	id := uuid.New()
	if w := do(e, http.MethodPost, "/v1/subscriptions/"+id.String()+"/extend", `{"days":0,"reason":"补偿故障"}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("天数 0: %d", w.Code)
	}
	w := do(e, http.MethodPost, "/v1/subscriptions/"+id.String()+"/extend", `{"days":7,"reason":"补偿故障时长"}`)
	if w.Code != http.StatusOK || f.extendDays != 7 {
		t.Fatalf("加时长: %d body=%s", w.Code, w.Body.String())
	}
	if got := decMap(t, w); got["subscription_id"] != id.String() || got["user_email"] != "a@example.com" {
		t.Fatalf("body: %v", got)
	}
}

// 4.7：换套餐、改到期、每期流量、限速、设备数的单项路由已删，只能经「调整」改（gin 未匹配回 404）。
func TestAdminSingleItemRoutesRemoved(t *testing.T) {
	f := &fakeSvc{}
	e := newEngine(f, true)
	id := uuid.New().String()
	for _, tail := range []string{"change-plan", "period-end", "traffic-override", "speed-override", "device-limit"} {
		if w := do(e, http.MethodPost, "/v1/subscriptions/"+id+"/"+tail, `{}`); w.Code != http.StatusNotFound {
			t.Fatalf("%s 应已删除: %d", tail, w.Code)
		}
	}
	if w := do(e, http.MethodPost, "/v1/subscriptions/"+id+"/quota", `{"metric":"traffic.bytes","period":"total","limit_bytes":null}`); w.Code != http.StatusOK {
		t.Fatalf("改流量上限仍保留: %d", w.Code)
	}
}

// 「调整」表单：省略的项不传（nil），对象里的 null 原样传（限速、设备数跟随套餐）；多余字段与坏套餐 id 不调 service。
func TestAdminAdjust(t *testing.T) {
	f := &fakeSvc{}
	e := newEngine(f, true)
	path := "/v1/subscriptions/" + uuid.New().String() + "/adjust"
	if w := do(e, http.MethodPost, path, `{"reason":"x"}`); w.Code != http.StatusBadRequest || f.adjust != nil {
		t.Fatalf("多余字段: %d", w.Code)
	}
	if w := do(e, http.MethodPost, path, `{"plan_id":"x"}`); w.Code != http.StatusUnprocessableEntity || f.adjust != nil {
		t.Fatalf("坏套餐 id: %d", w.Code)
	}
	plan := uuid.New()
	w := do(e, http.MethodPost, path, `{"plan_id":"`+plan.String()+`","traffic":{"mode":"limit","limit_bytes":7},"used_bytes":3,
		"period_end":"2030-01-02T03:04:05Z","speed":{"throttle_kbps":null},"devices":{"limit":0},"admin_note":""}`)
	if w.Code != http.StatusOK {
		t.Fatalf("调整: %d body=%s", w.Code, w.Body.String())
	}
	a := f.adjust
	if a == nil || a.PlanID == nil || *a.PlanID != plan || a.Traffic == nil || a.Traffic.Mode != "limit" || *a.Traffic.Limit != 7 ||
		*a.UsedBytes != 3 || a.PeriodEnd == nil || a.Speed == nil || a.Speed.Kbps != nil || a.Devices == nil || *a.Devices.Limit != 0 ||
		a.AdminNote == nil || *a.AdminNote != "" {
		t.Fatalf("表单项: %+v", a)
	}
	if got := decMap(t, w); fmt.Sprint(got["applied"]) != "[]" {
		t.Fatalf("applied 应是空数组: %v", got)
	}
	f.adjust = nil
	if w := do(e, http.MethodPost, path, `{"speed":{"throttle_kbps":512}}`); w.Code != http.StatusOK || f.adjust.Traffic != nil || f.adjust.Devices != nil || *f.adjust.Speed.Kbps != 512 {
		t.Fatalf("只改限速: %d %+v", w.Code, f.adjust)
	}
}
