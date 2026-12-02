package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/gin-gonic/gin"
)

func (f *fakeSettings) ResellerSettings(context.Context) (service.ResellerSettings, error) {
	return service.ResellerSettings{}, nil
}

func (f *fakeSettings) SetResellerSettings(context.Context, service.ResellerSettings) error {
	return nil
}

type fakeReseller struct {
	fakeSettings
	v service.ResellerSettings
}

func (f *fakeReseller) ResellerSettings(context.Context) (service.ResellerSettings, error) {
	return f.v, nil
}

func (f *fakeReseller) SetResellerSettings(_ context.Context, v service.ResellerSettings) error {
	f.v = v
	return nil
}

func TestResellerSettingsRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeReseller{v: service.ResellerSettings{DailyLimit: 200}}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))
	auth := map[string]string{"X-Test-Auth": "1"}

	if rec := do(e, http.MethodGet, "/v1/settings/reseller", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录应 401，got %d", rec.Code)
	}
	rec := do(e, http.MethodPost, "/v1/settings/reseller", `{"enabled":true,"discount_bp":2000,"daily_limit":150}`, auth)
	if rec.Code != http.StatusOK {
		t.Fatalf("post status %d body %s", rec.Code, rec.Body.String())
	}
	var out resellerSettingsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Enabled || out.DiscountBP != 2000 || out.DailyLimit != 150 {
		t.Fatalf("回读 %+v", out)
	}
	// 整份写：少一项 422；多一项 400
	if rec := do(e, http.MethodPost, "/v1/settings/reseller", `{"enabled":true,"discount_bp":2000}`, auth); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("缺字段应 422，got %d", rec.Code)
	}
	if rec := do(e, http.MethodPost, "/v1/settings/reseller", `{"enabled":true,"discount_bp":2000,"daily_limit":1,"x":1}`, auth); rec.Code != http.StatusBadRequest {
		t.Fatalf("未知字段应 400，got %d", rec.Code)
	}
}
