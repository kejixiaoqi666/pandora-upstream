package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/reseller/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// 改分销商的 discount_bp 有三种：不传不改、null 改回统一折扣、整数是专属折扣。解码口径同 httpx.BindJSON（encoding/json）。
func TestUpdateResellerDiscountShapes(t *testing.T) {
	decode := func(body string) updateResellerRequest {
		t.Helper()
		var r updateResellerRequest
		dec := json.NewDecoder(strings.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		return r
	}
	if d, err := decode(`{"note":"x"}`).discountUpdate(); err != nil || d != nil {
		t.Fatalf("不传应为不改，got %+v %v", d, err)
	}
	if d, err := decode(`{"discount_bp":null}`).discountUpdate(); err != nil || d == nil || d.BP != nil {
		t.Fatalf("null 应为改回统一，got %+v %v", d, err)
	}
	if d, err := decode(`{"discount_bp":3000}`).discountUpdate(); err != nil || d == nil || d.BP == nil || *d.BP != 3000 {
		t.Fatalf("整数应为专属折扣，got %+v %v", d, err)
	}
	for _, bad := range []string{`{"discount_bp":"30"}`, `{"discount_bp":30.5}`} {
		if _, err := decode(bad).discountUpdate(); err == nil {
			t.Fatalf("%s 应拒绝", bad)
		}
	}
}

// applyOnly 只实现申请（别的方法不该被调到，调到就 panic）。
type applyOnly struct{ Service }

func (applyOnly) Apply(context.Context, service.ApplyInput) (service.ApplicationView, error) {
	return service.ApplicationView{}, nil
}

// 分销申请按账号每小时 applyPerHour 次，超了 429；别的账号不受影响。
func TestApplyRateLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	user := uuid.New()
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	pass := func(c *gin.Context) { c.Next() }
	kit := route.Kit{
		RequireAuth: func(c *gin.Context) {
			id := user
			if c.GetHeader("X-Test-Other") != "" {
				id = uuid.Nil
			}
			authn.Set(c, authn.Principal{UserID: id})
			c.Next()
		},
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	}
	New(applyOnly{}, ratelimit.New(rdb)).RegisterPublic(e.Group("/v1"), kit)
	post := func(other bool) int {
		req := httptest.NewRequest(http.MethodPost, "/v1/me/reseller/apply", strings.NewReader(`{"contact":"x","channel":"","expected_volume":""}`))
		req.Header.Set("Content-Type", "application/json")
		if other {
			req.Header.Set("X-Test-Other", "1")
		}
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w.Code
	}
	for i := range applyPerHour {
		if code := post(false); code != http.StatusCreated {
			t.Fatalf("第 %d 次申请: %d", i+1, code)
		}
	}
	if code := post(false); code != http.StatusTooManyRequests {
		t.Fatalf("超过每小时 %d 次应 429，got %d", applyPerHour, code)
	}
	if code := post(true); code != http.StatusCreated {
		t.Fatalf("别的账号不受影响，got %d", code)
	}
}
