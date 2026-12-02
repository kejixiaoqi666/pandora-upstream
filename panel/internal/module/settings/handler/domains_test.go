package handler

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/httpx"
)

// 通信页：GET 带缺省的传输优先序；POST 只给 transport_order 时不碰通信域名，回写后的值。
func TestDomainsTransportOrder(t *testing.T) {
	gin.SetMode(gin.TestMode)
	fake := &fakeSettings{fallback: "https://panel.example.test"}
	h := New(fake)
	e := gin.New()
	e.Use(httpx.Errors())
	h.RegisterAdmin(e.Group("/v1"), testKit(h))

	rec := do(e, http.MethodGet, "/v1/settings/domains", "", map[string]string{"X-Test-Auth": "1"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	want := `{"node":{"url":"","stored":"","fallback":"https://panel.example.test"},"transport_order":["grpc","websocket","https"]}`
	if rec.Body.String() != want {
		t.Fatalf("body %s\nwant %s", rec.Body.String(), want)
	}

	hdrs := map[string]string{"X-Test-Auth": "1", "X-Test-Reauth": "1"}
	rec = do(e, http.MethodPost, "/v1/settings/domains", `{"transport_order":["websocket","grpc","https"]}`, hdrs)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if len(fake.transport) != 3 || fake.transport[0] != "websocket" || fake.nodeURL != "" {
		t.Fatalf("transport %v nodeURL %q", fake.transport, fake.nodeURL)
	}
	want = `{"node":{"url":"","stored":"","fallback":"https://panel.example.test"},"transport_order":["websocket","grpc","https"]}`
	if rec.Body.String() != want {
		t.Fatalf("body %s\nwant %s", rec.Body.String(), want)
	}
}
