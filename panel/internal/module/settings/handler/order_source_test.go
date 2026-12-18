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
	return service.OrderSource{}, nil
}

func (f *fakeSettings) SetOrderSource(ctx context.Context, v service.OrderSource) error {
	return nil
}

type fakeOrderSource struct {
	fakeSettings
	v service.OrderSource
}

func (f *fakeOrderSource) OrderSource(ctx context.Context) (service.OrderSource, error) {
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
		rec := do(e, m, "/v1/settings/order-source", `{"client_ua_rules":[]}`, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s 未登录 status %d", m, rec.Code)
		}
	}
}

func TestOrderSourceGetEmptyIsArray(t *testing.T) {
	e := orderSourceEngine(&fakeOrderSource{})
	rec := do(e, http.MethodGet, "/v1/settings/order-source", "", map[string]string{"X-Test-Auth": "1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["client_ua_rules"]) != "[]" {
		t.Fatalf("空表应是 []：%s", rec.Body.String())
	}
}

func TestSetOrderSource(t *testing.T) {
	fake := &fakeOrderSource{}
	e := orderSourceEngine(fake)
	hdrs := map[string]string{"X-Test-Auth": "1"}

	rec := do(e, http.MethodPost, "/v1/settings/order-source", `{"client_ua_rules":[{"name":"Windows","keyword":"QiqiWin"}]}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	var out orderSourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.ClientUARules) != 1 || out.ClientUARules[0].Keyword != "QiqiWin" {
		t.Fatalf("回读 %+v", out)
	}

	rec = do(e, http.MethodPost, "/v1/settings/order-source", `{}`, hdrs)
	if rec.Code != http.StatusUnprocessableEntity || errCode(t, rec) != "validation_failed" {
		t.Fatalf("缺字段 status %d code %s", rec.Code, errCode(t, rec))
	}
	rec = do(e, http.MethodPost, "/v1/settings/order-source", `{"client_ua_rules":[],"extra":1}`, hdrs)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("未知字段 status %d", rec.Code)
	}
}
