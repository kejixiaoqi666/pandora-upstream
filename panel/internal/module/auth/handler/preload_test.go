package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/aegispanel/aegis/internal/module/auth/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// 冷启动 refresh 顺带回首屏数据：只在用户端、带认得的 preload 时，以这次新换出的令牌的主人取，
// 每个取值只回自己那一项；取不到照旧只回令牌。
func TestRefreshPreload(t *testing.T) {
	gin.SetMode(gin.TestMode)
	owner := uuid.New()
	other := uuid.New()
	engine := func(aud string, preload Preload) *gin.Engine {
		f := &fakeAuth{
			refreshOut: service.Tokens{AccessToken: "new-at", ExpiresIn: 900, Refresh: "sid.next"},
			// 请求自己带的是别人的旧令牌：顺带取的数据必须按新令牌的主人算，不能按请求头
			principals: map[string]authn.Principal{
				"new-at":   {UserID: owner, Audience: aud},
				"stale-at": {UserID: other, Audience: aud},
			},
		}
		e := gin.New()
		e.Use(httpx.Errors())
		h := New(f, nil, Options{AuthPerMin: 10})
		h.UsePreload(PreloadSubscriptions, preload)
		// 待支付单用另一份读取，回出来带上标记，好分清两项没串
		h.UsePreload(PreloadPendingOrders, func(ctx context.Context) (any, error) {
			v, err := preload(ctx)
			return map[string]any{"pending": v}, err
		})
		e.Use(h.Authenticate(aud), h.DomainGuard(aud))
		k := route.Kit{RequireAuth: h.RequireAuth()}
		if aud == authn.AudiencePublic {
			h.RegisterPublic(e.Group("/v1"), k)
		} else {
			h.RegisterAdmin(e.Group("/v1"), k)
		}
		return e
	}
	whose := func(ctx context.Context) (any, error) {
		p, ok := authn.From(ctx)
		if !ok {
			return nil, errors.New("no principal")
		}
		return map[string]string{"user": p.UserID.String()}, nil
	}
	call := func(e *gin.Engine, path, cookie string) map[string]json.RawMessage {
		t.Helper()
		rec := doJSON(e, http.MethodPost, path, "", map[string]string{"Cookie": cookie + "=old.raw"})
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status %d body %s", path, rec.Code, rec.Body.String())
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		if string(m["access_token"]) != `"new-at"` {
			t.Fatalf("%s 令牌没回: %s", path, rec.Body.String())
		}
		return m
	}

	pub := engine(authn.AudiencePublic, whose)
	m := call(pub, "/v1/auth/refresh?preload=subscriptions", publicRefreshCookie)
	if want := `{"user":"` + owner.String() + `"}`; string(m["me_subscriptions"]) != want {
		t.Fatalf("me_subscriptions = %s, want %s", m["me_subscriptions"], want)
	}
	// 请求头带着别人的令牌（Authenticate 已把那个人放进 ctx），顺带取的仍是新令牌的主人
	rec := doJSON(pub, http.MethodPost, "/v1/auth/refresh?preload=subscriptions", "", map[string]string{
		"Cookie": publicRefreshCookie + "=old.raw", "Authorization": "Bearer stale-at",
	})
	if !json.Valid(rec.Body.Bytes()) || !containsUser(rec.Body.Bytes(), owner) {
		t.Fatalf("带旧令牌时取错了人: %s", rec.Body.String())
	}

	// 停在订单页：只回待支付单，同样按新令牌的主人取
	m = call(pub, "/v1/auth/refresh?preload=pending_orders", publicRefreshCookie)
	if want := `{"pending":{"user":"` + owner.String() + `"}}`; string(m["pending_orders"]) != want {
		t.Fatalf("pending_orders = %s, want %s", m["pending_orders"], want)
	}
	if v, ok := m["me_subscriptions"]; ok {
		t.Fatalf("preload=pending_orders 不该带套餐: %s", v)
	}
	if v, ok := call(pub, "/v1/auth/refresh?preload=subscriptions", publicRefreshCookie)["pending_orders"]; ok {
		t.Fatalf("preload=subscriptions 不该带待支付单: %s", v)
	}

	for name, path := range map[string]string{
		"不带参数":  "/v1/auth/refresh",
		"认不得的值": "/v1/auth/refresh?preload=orders",
	} {
		m := call(pub, path, publicRefreshCookie)
		for _, key := range []string{"me_subscriptions", "pending_orders"} {
			if v, ok := m[key]; ok {
				t.Fatalf("%s 不该带 %s: %s", name, key, v)
			}
		}
	}
	admin := engine(authn.AudienceAdmin, whose)
	if v, ok := call(admin, "/v1/auth/refresh?preload=subscriptions", adminRefreshCookie)["me_subscriptions"]; ok {
		t.Fatalf("后台不该带数据: %s", v)
	}
	if v, ok := call(admin, "/v1/auth/refresh?preload=pending_orders", adminRefreshCookie)["pending_orders"]; ok {
		t.Fatalf("后台不该带待支付单: %s", v)
	}
	failing := engine(authn.AudiencePublic, func(context.Context) (any, error) { return nil, errors.New("db down") })
	if v, ok := call(failing, "/v1/auth/refresh?preload=subscriptions", publicRefreshCookie)["me_subscriptions"]; ok {
		t.Fatalf("取失败时不该带数据: %s", v)
	}
	if v, ok := call(failing, "/v1/auth/refresh?preload=pending_orders", publicRefreshCookie)["pending_orders"]; ok {
		t.Fatalf("取失败时不该带待支付单: %s", v)
	}
}

func containsUser(body []byte, id uuid.UUID) bool {
	var m struct {
		MeSubscriptions struct {
			User string `json:"user"`
		} `json:"me_subscriptions"`
	}
	return json.Unmarshal(body, &m) == nil && m.MeSubscriptions.User == id.String()
}
