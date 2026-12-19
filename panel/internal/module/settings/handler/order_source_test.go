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

func (f *fakeSettings) OrderSource(ctx context.Context) (service.OrderSource, error) {
	return service.OrderSource{ClientUARules: []service.ClientUARule{}}, nil
}

func (f *fakeSettings) SetOrderSource(ctx context.Context, v service.OrderSource) error {
	return nil
}

type fakeOrderSource struct {
	fakeSettings
	v service.OrderSource
}

func (f *fakeOrderSource) OrderSource(ctx context.Context) (service.OrderSource, error) {
	if f.v.ClientUARules == nil {
		return service.OrderSource{ClientUARules: []service.ClientUARule{}}, nil
	}
	return f.v, nil
}

func (f *fakeOrderSource) SetOrderSource(ctx context.Context, v service.OrderSource) error {
	f.v = v
	return nil
}

func orderSourceEngine(fake Settings) *gin.Engine {
	gin.SetMode(gin.TestMode)
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))
	return e
}

func TestOrderSourceRequiresAuth(t *testing.T) {
	e := orderSourceEngine(&fakeOrderSource{})
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		if rec := do(e, m, "/v1/settings/order-source", `{"client_ua_rules":[]}`, nil); rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s 未登录 status %d", m, rec.Code)
		}
	}
}

func TestOrderSourceGetAndSet(t *testing.T) {
	fake := &fakeOrderSource{}
	e := orderSourceEngine(fake)
	hdrs := map[string]string{"X-Test-Auth": "1"}

	rec := do(e, http.MethodGet, "/v1/settings/order-source", "", hdrs)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"client_ua_rules":[]}` {
		t.Fatalf("空表应是 []：status %d body %s", rec.Code, rec.Body.String())
	}

	rec = do(e, http.MethodPost, "/v1/settings/order-source", `{"client_ua_rules":[{"name":"Windows","keyword":"DemoWin"}]}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	var out orderSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.ClientUARules) != 1 || out.ClientUARules[0] != (clientUARuleDTO{Name: "Windows", Keyword: "DemoWin"}) {
		t.Fatalf("回读 %+v", out)
	}

	if rec = do(e, http.MethodPost, "/v1/settings/order-source", `{}`, hdrs); rec.Code != http.StatusUnprocessableEntity || errCode(t, rec) != "validation_failed" {
		t.Fatalf("缺字段 status %d", rec.Code)
	}
	if rec = do(e, http.MethodPost, "/v1/settings/order-source", `{"client_ua_rules":[],"extra":1}`, hdrs); rec.Code != http.StatusBadRequest {
		t.Fatalf("未知字段 status %d", rec.Code)
	}
}
