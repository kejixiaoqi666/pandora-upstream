package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
)

type historyFake struct {
	Service
	called bool
	filter service.GatewayHistoryFilter
}

func (f *historyFake) ListGatewayHistory(_ context.Context, q service.GatewayHistoryFilter) (service.GatewayHistoryList, error) {
	f.called = true
	f.filter = q
	return service.GatewayHistoryList{Rows: []service.GatewayHistoryRow{}, Total: 0, Summary: service.GatewayHistorySummary{Total: 10, Recorded: 4, Loopback: 3, Private: 2, Unknown: 1, Linked: 6, Anonymous: 4, Accounts: 2}}, nil
}
func TestGatewayHistoryHTTP(t *testing.T) {
	for _, logged := range []bool{false, true} {
		f := &historyFake{}
		gin.SetMode(gin.TestMode)
		e := gin.New()
		e.Use(httpx.Errors())
		auth := func(c *gin.Context) {
			if !logged {
				c.Abort()
				return
			}
			c.Next()
		}
		if !logged {
			auth = func(c *gin.Context) { c.Abort(); c.Status(http.StatusUnauthorized) }
		}
		New(f, nil).RegisterAdmin(e.Group("/v1"), route.Kit{RequireAuth: auth, Idempotency: func(string) gin.HandlerFunc { return func(c *gin.Context) { c.Next() } }})
		w := doPool(e, http.MethodGet, "/v1/guard/gateway-history", "")
		if !logged {
			if w.Code != 401 || f.called {
				t.Fatal("历史路由必须登录")
			}
			continue
		}
		if w.Code != 200 || !f.called {
			t.Fatalf("查询失败: %d %s", w.Code, w.Body)
		}
		var data map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
			t.Fatal(err)
		}
		poolExpectKeys(t, poolSortedKeys(data), "rows", "summary", "total")
		summary := data["summary"].(map[string]any)
		poolExpectKeys(t, poolSortedKeys(summary), "accounts", "anonymous", "linked", "loopback", "private", "recorded", "total", "unknown")
		if summary["total"] != float64(10) || summary["accounts"] != float64(2) {
			t.Fatalf("汇总映射不对: %+v", summary)
		}
		w = doPool(e, http.MethodGet, "/v1/guard/gateway-history?anonymous=private", "")
		if w.Code != 200 || f.filter.Anonymous != "private" {
			t.Fatal("未传递未关联筛选")
		}
		f.called = false
		for _, query := range []string{"?user_id=wrong", "?offset=bad", "?limit=0"} {
			w = doPool(e, http.MethodGet, "/v1/guard/gateway-history"+query, "")
			if w.Code != errs.New(errs.ValidationFailed).Status() || f.called {
				t.Fatalf("非法筛选未被拒绝: %s %d", query, w.Code)
			}
		}
	}
}
