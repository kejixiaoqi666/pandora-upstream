package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	"github.com/aegispanel/aegis/internal/module/reseller/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// 改分销商的 discount_bp、daily_limit 各有三种：不传不改、null 改回统一值、整数是专属值。解码口径同 httpx.BindJSON（encoding/json）。
func TestUpdateResellerOptionalShapes(t *testing.T) {
	decode := func(body string) service.ResellerUpdate {
		t.Helper()
		var r updateResellerRequest
		dec := json.NewDecoder(strings.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		u, err := r.update()
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		return u
	}
	if u := decode(`{"note":"x"}`); u.Discount != nil || u.DailyLimit != nil {
		t.Fatalf("不传应为不改，got %+v", u)
	}
	if u := decode(`{"discount_bp":null,"daily_limit":null}`); u.Discount == nil || u.Discount.BP != nil || u.DailyLimit == nil || u.DailyLimit.N != nil {
		t.Fatalf("null 应为改回统一，got %+v", u)
	}
	if u := decode(`{"discount_bp":3000}`); u.Discount == nil || u.Discount.BP == nil || *u.Discount.BP != 3000 || u.DailyLimit != nil || u.ConfirmAboveUnified {
		t.Fatalf("整数应为专属折扣、上限不动、没确认，got %+v", u)
	}
	if u := decode(`{"discount_bp":3000,"confirm_above_unified":true}`); !u.ConfirmAboveUnified {
		t.Fatalf("确认字段要传给 service，got %+v", u)
	}
	if u := decode(`{"daily_limit":50}`); u.DailyLimit == nil || u.DailyLimit.N == nil || *u.DailyLimit.N != 50 || u.Discount != nil {
		t.Fatalf("整数应为专属上限、折扣不动，got %+v", u)
	}
	for _, bad := range []string{`{"discount_bp":"30"}`, `{"discount_bp":30.5}`, `{"daily_limit":"5"}`, `{"daily_limit":1.5}`} {
		var r updateResellerRequest
		if err := json.Unmarshal([]byte(bad), &r); err != nil {
			t.Fatal(err)
		}
		if _, err := r.update(); err == nil {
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

// previewOnly 只实现销毁预估，回给定的结果。
type previewOnly struct {
	Service
	got ordersvc.ResellerDestroyPreview
}

func (p previewOnly) DestroyPreview(context.Context, uuid.UUID) (ordersvc.ResellerDestroyPreview, error) {
	return p.got, nil
}

// 销毁预估的 7 天窗口剩余秒数向上取整（还剩不到 1 秒时仍是全额退，不能显示成 0）；按用量折算的为 null。
func TestDestroyPreviewWindowSecondsRoundUp(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pass := func(c *gin.Context) { c.Next() }
	kit := route.Kit{
		RequireAuth: func(c *gin.Context) { authn.Set(c, authn.Principal{UserID: uuid.New()}); c.Next() },
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	}
	for _, tc := range []struct {
		name string
		rule string
		left time.Duration
		want string
	}{
		{"还剩 500 毫秒", ordersvc.ResellerRefundFlatWindow, 500 * time.Millisecond, `1`},
		{"还剩 4 天又 1.5 秒", ordersvc.ResellerRefundFlatWindow, 4*24*time.Hour + 1500*time.Millisecond, `345602`},
		{"正好 4 天", ordersvc.ResellerRefundFlatWindow, 4 * 24 * time.Hour, `345600`},
		{"窗口已过", ordersvc.ResellerRefundFlatWindow, 0, `0`},
		{"按用量折算", ordersvc.ResellerRefundProrated, 0, `null`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := gin.New()
			e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
			svc := previewOnly{got: ordersvc.ResellerDestroyPreview{Rule: tc.rule, Refund: decimal.RequireFromString("24"), WindowRemaining: tc.left}}
			New(svc, nil).RegisterPublic(e.Group("/v1"), kit)
			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/me/reseller/subscriptions/"+uuid.NewString()+"/destroy-preview", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("状态 %d：%s", w.Code, w.Body)
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if got := string(body["window_remaining_seconds"]); got != tc.want {
				t.Fatalf("window_remaining_seconds=%s，期望 %s（%s）", got, tc.want, w.Body)
			}
			if string(body["refund"]) != "2400" {
				t.Fatalf("refund=%s", body["refund"])
			}
		})
	}
}

// approveOnly 只实现通过申请，记下收到的条件。
type approveOnly struct {
	Service
	got *service.ApproveInput
}

func (a approveOnly) Approve(_ context.Context, _ uuid.UUID, in service.ApproveInput) error {
	*a.got = in
	return nil
}

// 通过申请的请求体可省（旧调用方不带体）：省掉是跟统一值；带了就按带的传给 service。
func TestApproveBodyOptional(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pass := func(c *gin.Context) { c.Next() }
	kit := route.Kit{
		RequireAuth: func(c *gin.Context) { authn.Set(c, authn.Principal{UserID: uuid.New()}); c.Next() },
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	}
	var got service.ApproveInput
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	New(approveOnly{got: &got}, nil).RegisterAdmin(e.Group("/v1"), kit)
	post := func(body string) int {
		got = service.ApproveInput{DiscountBP: new(int)} // 先放个非空值，确认每次都被覆盖
		req := httptest.NewRequest(http.MethodPost, "/v1/reseller/applications/"+uuid.NewString()+"/approve", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		e.ServeHTTP(w, req)
		return w.Code
	}
	if code := post(""); code != http.StatusNoContent || got.DiscountBP != nil || got.DailyLimit != nil {
		t.Fatalf("不带体应跟统一值，got %d %+v", code, got)
	}
	if code := post(`{"discount_bp":1500,"daily_limit":50}`); code != http.StatusNoContent || got.DiscountBP == nil || *got.DiscountBP != 1500 || got.DailyLimit == nil || *got.DailyLimit != 50 {
		t.Fatalf("带体应按带的传，got %d %+v", code, got)
	}
	if code := post(`{"discount_bp":3000,"confirm_above_unified":true}`); code != http.StatusNoContent || !got.ConfirmAboveUnified {
		t.Fatalf("确认字段要传给 service，got %d %+v", code, got)
	}
	if code := post(`{"discount_bp":"15"}`); code != http.StatusBadRequest {
		t.Fatalf("类型不对应 400，got %d", code)
	}
}

// telegramOnly 只实现改群链接：记下收到的原文，回给定的错误。
type telegramOnly struct {
	Service
	got *string
	err error
}

func (t telegramOnly) SetTelegram(_ context.Context, raw string) error {
	*t.got = raw
	return t.err
}

// POST /me/reseller/telegram：要登录；请求体原样交给 service（规整与校验在 service），service 的拒绝照原样回（不是分销商 / 暂停 403、链接不合法 422 带字段）；多余字段 400。
func TestSetTelegramRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pass := func(c *gin.Context) { c.Next() }
	kit := route.Kit{
		RequireAuth: func(c *gin.Context) {
			if c.GetHeader("X-Test-Anon") != "" {
				httpx.Fail(c, errs.New(errs.Unauthorized))
				c.Abort()
				return
			}
			authn.Set(c, authn.Principal{UserID: uuid.New()})
			c.Next()
		},
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	}
	for _, tc := range []struct {
		name, body string
		anon       bool
		svcErr     error
		want       int
		wantRaw    string
		wantField  string
	}{
		{name: "保存", body: `{"telegram_url":" https://t.me/+AbCd "}`, want: http.StatusNoContent, wantRaw: " https://t.me/+AbCd "},
		{name: "没登录", body: `{"telegram_url":"https://t.me/x"}`, anon: true, want: http.StatusUnauthorized},
		{name: "不是分销商或已暂停", body: `{"telegram_url":"https://t.me/x"}`, svcErr: errs.Newf(errs.Forbidden, "你的分销资格已暂停，请联系客服"), want: http.StatusForbidden, wantRaw: "https://t.me/x"},
		{name: "链接不合法", body: `{"telegram_url":"https://evil.example/g"}`, svcErr: errs.Invalid(map[string]string{"telegram_url": "x"}), want: http.StatusUnprocessableEntity, wantRaw: "https://evil.example/g", wantField: "telegram_url"},
		{name: "多余字段", body: `{"telegram_url":"","url":"x"}`, want: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := "<未调用>"
			e := gin.New()
			e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
			New(telegramOnly{got: &got, err: tc.svcErr}, nil).RegisterPublic(e.Group("/v1"), kit)
			req := httptest.NewRequest(http.MethodPost, "/v1/me/reseller/telegram", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.anon {
				req.Header.Set("X-Test-Anon", "1")
			}
			w := httptest.NewRecorder()
			e.ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("状态 %d，期望 %d：%s", w.Code, tc.want, w.Body)
			}
			want := tc.wantRaw
			if want == "" {
				want = "<未调用>"
			}
			if got != want {
				t.Fatalf("service 收到 %q，期望 %q", got, want)
			}
			if tc.wantField != "" && !strings.Contains(w.Body.String(), `"`+tc.wantField+`"`) {
				t.Fatalf("错误应带字段 %s：%s", tc.wantField, w.Body)
			}
		})
	}
}

// listOnly 只实现分销列表，回给定的几份。
type listOnly struct {
	Service
	items []subsvc.ResellerItem
}

func (l listOnly) Subscriptions(context.Context, subsvc.ResellerFilter) (subsvc.ResellerPage, error) {
	return subsvc.ResellerPage{Items: l.items, Total: len(l.items)}, nil
}

func (listOnly) AccountPasswords(context.Context, []uuid.UUID) (map[uuid.UUID]identitysvc.ResellerAccountInfo, error) {
	return map[uuid.UUID]identitysvc.ResellerAccountInfo{}, nil
}

// 分销列表的 paused_by：没暂停为 null、暂停中为来源值；不能是空串（前端 schema 只收 null 或 system / reseller / admin，
// 空串会让整个列表与新开订阅的交付弹层校验失败）。
func TestSubscriptionsPausedByNullWhenNotPaused(t *testing.T) {
	gin.SetMode(gin.TestMode)
	pass := func(c *gin.Context) { c.Next() }
	kit := route.Kit{
		RequireAuth: func(c *gin.Context) { authn.Set(c, authn.Principal{UserID: uuid.New()}); c.Next() },
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	}
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	now := time.Now()
	svc := listOnly{items: []subsvc.ResellerItem{
		{ID: uuid.New(), PlanID: uuid.New(), State: "live", PeriodEnd: now, CreatedAt: now},
		{ID: uuid.New(), PlanID: uuid.New(), State: "live", PeriodEnd: now, CreatedAt: now, PausedBy: "system"},
	}}
	New(svc, nil).RegisterPublic(e.Group("/v1"), kit)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/me/reseller/subscriptions", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("状态 %d：%s", w.Code, w.Body)
	}
	var body struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != 2 {
		t.Fatalf("应有 2 份：%s", w.Body)
	}
	if got := string(body.Items[0]["paused_by"]); got != "null" {
		t.Fatalf("没暂停的 paused_by=%s，期望 null", got)
	}
	if got := string(body.Items[1]["paused_by"]); got != `"system"` {
		t.Fatalf("暂停中的 paused_by=%s，期望 \"system\"", got)
	}
}
