package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// deliverySvc 是订阅分发接口的替身：记下入参、返回预设值；其余方法走嵌入的 nil 接口，被调到会 panic。
type deliverySvc struct {
	Service
	pullRes     service.PullResult
	pullErr     error
	pullReq     service.PullRequest
	links       []service.Link
	rotateURL   string
	rotateID    uuid.UUID
	nodes       []service.NodePreview
	usage       service.DailyUsage
	usageDays   int
	adminReason string
	adminOut    service.AdminRotateResult
	revealOut   service.AdminRevealResult
	revealErr   error
	dohOut      []byte
	dohErr      error
	dohReq      service.DoHRequest
	// legacyOn、legacyErr 是旧版订阅地址发布开关的读数；零值即缺省的「关」
	legacyOn  bool
	legacyErr error
}

func (f *deliverySvc) LegacyLinkEnabled(context.Context) (bool, error) {
	return f.legacyOn, f.legacyErr
}

func (f *deliverySvc) ResolveDoH(_ context.Context, req service.DoHRequest) ([]byte, error) {
	f.dohReq = req
	return f.dohOut, f.dohErr
}

func (f *deliverySvc) Pull(_ context.Context, req service.PullRequest) (service.PullResult, error) {
	f.pullReq = req
	return f.pullRes, f.pullErr
}

func (f *deliverySvc) MyLinks(context.Context) ([]service.Link, error) { return f.links, nil }

func (f *deliverySvc) MyRotate(_ context.Context, id uuid.UUID) (string, error) {
	f.rotateID = id
	return f.rotateURL, nil
}

func (f *deliverySvc) MyNodes(context.Context, uuid.UUID) ([]service.NodePreview, error) {
	return f.nodes, nil
}

func (f *deliverySvc) MyUsage(_ context.Context, _ uuid.UUID, days int) (service.DailyUsage, error) {
	f.usageDays = days
	return f.usage, nil
}

func (f *deliverySvc) AdminRotate(_ context.Context, _ uuid.UUID, reason string) (service.AdminRotateResult, error) {
	f.adminReason = reason
	return f.adminOut, nil
}

func (f *deliverySvc) AdminReveal(_ context.Context, _ uuid.UUID, reason string) (service.AdminRevealResult, error) {
	f.adminReason = reason
	return f.revealOut, f.revealErr
}

// rootEngine 建只挂订阅拉取根路由的引擎。
func rootEngine(svc Service) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	h := New(svc, nil, 0)
	h.RegisterRoot(e)
	e.NoRoute(h.LegacyNoRoute(httpx.NoRoute)...)
	return e
}

// keysOf 返回对象的键（排序后）。
func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// sameKeys 断言对象恰好有这些键。
func sameKeys(t *testing.T, m map[string]any, want ...string) {
	t.Helper()
	sort.Strings(want)
	if got := keysOf(m); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("键 %v，想要 %v", got, want)
	}
}

func TestSubscribeCanceledErrorIsDebug(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	e := gin.New()
	e.Use(httpx.RequestID(zap.New(core)), httpx.Errors())
	New(&deliverySvc{pullErr: fmt.Errorf("pull: %w", context.Canceled)}, nil, 0).RegisterRoot(e)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/a1b2c3d4e5f6/tok", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404", w.Code)
	}
	entries := logs.FilterMessage("订阅拉取失败").All()
	if len(entries) != 1 || entries[0].Level != zap.DebugLevel {
		t.Fatalf("canceled subscription logs=%v, want one debug entry", entries)
	}
}

// 请求已取消但服务返回的是独立故障：仍是 Error，不能被当成取消吞掉。
func TestSubscribeIndependentErrorIsError(t *testing.T) {
	core, logs := observer.New(zap.DebugLevel)
	e := gin.New()
	e.Use(httpx.RequestID(zap.New(core)), httpx.Errors())
	New(&deliverySvc{pullErr: errors.New("database unavailable")}, nil, 0).RegisterRoot(e)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodGet, "/a1b2c3d4e5f6/tok", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("status=%d, want 404", w.Code)
	}
	entries := logs.FilterMessage("订阅拉取失败").All()
	if len(entries) != 1 || entries[0].Level != zap.ErrorLevel {
		t.Fatalf("independent subscription failure logs=%v, want one error entry", entries)
	}
}

func TestSubscribeOKHeaders(t *testing.T) {
	f := &deliverySvc{pullRes: service.PullResult{
		Body:                []byte("proxies: []\n"),
		ContentType:         "text/yaml; charset=utf-8",
		ETag:                `"0123456789abcdef"`,
		Userinfo:            service.Userinfo{Upload: 0, Download: 10, Total: 100, Expire: 1700000000},
		UpdateIntervalHours: 12,
		ContentDisposition:  "attachment; filename=x",
	}}
	w := do(rootEngine(f), http.MethodGet, "/a1b2c3d4e5f6/tok.yaml?flag=clash", "")
	if w.Code != http.StatusOK || w.Body.String() != "proxies: []\n" {
		t.Fatalf("%d body=%q", w.Code, w.Body.String())
	}
	h := w.Header()
	checks := map[string]string{
		"Content-Type":            "text/yaml; charset=utf-8",
		"Subscription-Userinfo":   "upload=0; download=10; total=100; expire=1700000000",
		"Profile-Update-Interval": "12",
		"Cache-Control":           "private, no-cache, must-revalidate",
		"Content-Disposition":     "attachment; filename=x",
		"X-Robots-Tag":            "noindex, nofollow",
		"ETag":                    `"0123456789abcdef"`,
	}
	for k, v := range checks {
		if h.Get(k) != v {
			t.Fatalf("%s = %q，想要 %q", k, h.Get(k), v)
		}
	}
	if h.Get("Profile-Web-Page-Url") != "" {
		t.Fatalf("生效中不该带续费页: %q", h.Get("Profile-Web-Page-Url"))
	}
	if f.pullReq != (service.PullRequest{Prefix: "a1b2c3d4e5f6", Token: "tok.yaml", Target: "clash", Host: "example.com"}) {
		t.Fatalf("pullReq %+v", f.pullReq)
	}
}

// If-None-Match 命中（service 判定 NotModified）时回 304：正文不重传，但实时流量/到期等响应头照常给。
func TestSubscribeNotModified(t *testing.T) {
	f := &deliverySvc{pullRes: service.PullResult{
		ContentType:         "text/yaml; charset=utf-8",
		ETag:                `"0123456789abcdef"`,
		NotModified:         true,
		Userinfo:            service.Userinfo{Download: 20, Total: 100},
		UpdateIntervalHours: 12,
		ContentDisposition:  "attachment; filename=x",
	}}
	req := httptest.NewRequest(http.MethodGet, "/a1b2c3d4e5f6/tok", nil)
	req.Header.Set("If-None-Match", `"0123456789abcdef"`)
	w := httptest.NewRecorder()
	rootEngine(f).ServeHTTP(w, req)
	if w.Code != http.StatusNotModified {
		t.Fatalf("%d", w.Code)
	}
	if w.Body.Len() != 0 {
		t.Fatalf("304 不该带正文 %q", w.Body.String())
	}
	h := w.Header()
	if h.Get("ETag") != `"0123456789abcdef"` || h.Get("Subscription-Userinfo") != "upload=0; download=20; total=100" {
		t.Fatalf("头 %v", h)
	}
	if h.Get("Cache-Control") != "private, no-cache, must-revalidate" {
		t.Fatalf("Cache-Control = %q", h.Get("Cache-Control"))
	}
	// 请求头原样交给 service 判定
	if f.pullReq.IfNoneMatch != `"0123456789abcdef"` {
		t.Fatalf("IfNoneMatch = %q", f.pullReq.IfNoneMatch)
	}
}

func TestSubscribeExpiredHeaders(t *testing.T) {
	f := &deliverySvc{pullRes: service.PullResult{
		Body:                []byte("x"),
		ContentType:         "text/plain; charset=utf-8",
		Userinfo:            service.Userinfo{Download: 1, Total: 2},
		UpdateIntervalHours: 1,
		Expired:             true,
		WebPageURL:          "https://panel.example.test/#/checkout?renew=x",
	}}
	w := do(rootEngine(f), http.MethodGet, "/a1b2c3d4e5f6/tok", "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d", w.Code)
	}
	h := w.Header()
	if h.Get("Profile-Web-Page-Url") != "https://panel.example.test/#/checkout?renew=x" || h.Get("Profile-Update-Interval") != "1" {
		t.Fatalf("头 %v", h)
	}
	if strings.Contains(h.Get("Subscription-Userinfo"), "expire=") {
		t.Fatalf("Expire 为 0 不该输出: %q", h.Get("Subscription-Userinfo"))
	}
}

func TestSubscribeDecoy(t *testing.T) {
	for name, err := range map[string]error{"拒绝": service.ErrPullDenied, "内部错误": errors.New("boom")} {
		t.Run(name, func(t *testing.T) {
			w := do(rootEngine(&deliverySvc{pullErr: err}), http.MethodGet, "/a1b2c3d4e5f6/tok", "")
			if w.Code != http.StatusNotFound || w.Body.String() != decoyPage {
				t.Fatalf("%d body=%q", w.Code, w.Body.String())
			}
			h := w.Header()
			if h.Get("Content-Type") != "text/html; charset=utf-8" {
				t.Fatalf("Content-Type %q", h.Get("Content-Type"))
			}
			if h.Get("X-Robots-Tag") != "noindex, nofollow" {
				t.Fatalf("X-Robots-Tag = %q", h.Get("X-Robots-Tag"))
			}
			for _, k := range []string{"Subscription-Userinfo", "Cache-Control", "Content-Disposition"} {
				if h.Get(k) != "" {
					t.Fatalf("伪装页不该带 %s", k)
				}
			}
		})
	}
}

func TestSubscribeRateLimited(t *testing.T) {
	f := &deliverySvc{pullErr: &errs.Error{Code: errs.RateLimited, Message: "x", RetryAfterSeconds: 120}}
	w := do(rootEngine(f), http.MethodGet, "/a1b2c3d4e5f6/tok", "")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "120" || w.Body.String() != "too many requests\n" {
		t.Fatalf("%d %q body=%q", w.Code, w.Header().Get("Retry-After"), w.Body.String())
	}
}

func TestSubscribeUnavailable(t *testing.T) {
	w := do(rootEngine(&deliverySvc{pullErr: service.ErrDeliveryUnavailable}), http.MethodGet, "/a1b2c3d4e5f6/tok", "")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d body=%s", w.Code, w.Body.String())
	}
	if code := decMap(t, w)["error"].(map[string]any)["code"]; code != "service_unavailable" {
		t.Fatalf("code %v", code)
	}
}

func TestSubscriptionLinksShape(t *testing.T) {
	at := time.Date(2026, 10, 1, 8, 0, 0, 0, time.FixedZone("x", 8*3600))
	f := &deliverySvc{links: []service.Link{
		{SubscriptionID: uuid.New(), URL: "https://panel.example.test/p/t1", FetchCount: 3, LastFetchedAt: &at, DistinctSources24h: 2},
		{SubscriptionID: uuid.New(), URL: "https://panel.example.test/p/t2", Expired: true},
	}}
	e := newEngine(f, false)
	w := do(e, http.MethodGet, "/v1/me/subscription-links", "")
	if w.Code != http.StatusOK {
		t.Fatalf("%d", w.Code)
	}
	links := decMap(t, w)["links"].([]any)
	if len(links) != 2 {
		t.Fatalf("links %v", links)
	}
	first := links[0].(map[string]any)
	sameKeys(t, first, "subscription_id", "url", "fetch_count", "last_fetched_at", "distinct_sources_24h", "expired", "import")
	if first["last_fetched_at"] != "2026-10-01T00:00:00Z" {
		t.Fatalf("first %v", first)
	}
	if second := links[1].(map[string]any); second["last_fetched_at"] != nil || second["expired"] != true {
		t.Fatalf("second %v", second)
	}
	f.links = nil
	if w := do(e, http.MethodGet, "/v1/me/subscription-links", ""); !strings.Contains(w.Body.String(), `"links":[]`) {
		t.Fatalf("空列表: %s", w.Body.String())
	}
}

func TestRotateLink(t *testing.T) {
	f := &deliverySvc{rotateURL: "https://panel.example.test/p/new"}
	e := newEngine(f, false)
	if w := do(e, http.MethodPost, "/v1/me/subscriptions/not-a-uuid/rotate", ""); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id: %d", w.Code)
	}
	id := uuid.New()
	w := do(e, http.MethodPost, "/v1/me/subscriptions/"+id.String()+"/rotate", "")
	if w.Code != http.StatusOK || f.rotateID != id {
		t.Fatalf("%d %v", w.Code, f.rotateID)
	}
	got := decMap(t, w)
	sameKeys(t, got, "url")
	if got["url"] != "https://panel.example.test/p/new" {
		t.Fatalf("%v", got)
	}
}

func TestSubscriptionNodes(t *testing.T) {
	f := &deliverySvc{nodes: []service.NodePreview{
		{Name: "香港 01", Protocol: "vless", TrafficRate: 1},
		{Name: "日本 01", Protocol: "trojan", TrafficRate: 1.5},
	}}
	e := newEngine(f, false)
	path := "/v1/me/subscriptions/" + uuid.NewString() + "/nodes"
	w := do(e, http.MethodGet, path, "")
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %q", w.Code, w.Header().Get("Cache-Control"))
	}
	got := decMap(t, w)
	if got["count"] != float64(2) {
		t.Fatalf("count %v", got["count"])
	}
	sameKeys(t, got["nodes"].([]any)[0].(map[string]any), "name", "protocol", "traffic_rate")
	f.nodes = nil
	if w := do(e, http.MethodGet, path, ""); !strings.Contains(w.Body.String(), `"nodes":[]`) {
		t.Fatalf("空列表: %s", w.Body.String())
	}
}

func TestSubscriptionUsage(t *testing.T) {
	f := &deliverySvc{usage: service.DailyUsage{
		Timezone:    "Asia/Shanghai",
		PeriodStart: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
		Days:        []service.UsageDay{{Date: "2026-10-12", Bytes: 5}},
		TodayBytes:  5, AvgDailyBytes: 5,
	}}
	e := newEngine(f, false)
	base := "/v1/me/subscriptions/" + uuid.NewString() + "/usage"
	for _, q := range []string{"?days=0", "?days=94", "?days=abc"} {
		w := do(e, http.MethodGet, base+q, "")
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: %d", q, w.Code)
		}
		fields, _ := decMap(t, w)["error"].(map[string]any)["fields"].(map[string]any)
		if _, ok := fields["days"]; !ok {
			t.Fatalf("%s: 没有 fields.days: %s", q, w.Body.String())
		}
	}
	w := do(e, http.MethodGet, base, "")
	if w.Code != http.StatusOK || f.usageDays != 0 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d days=%d", w.Code, f.usageDays)
	}
	got := decMap(t, w)
	sameKeys(t, got, "timezone", "period_start", "period_end", "days", "today_bytes", "avg_daily_bytes")
	if got["period_end"] != nil || got["timezone"] != "Asia/Shanghai" {
		t.Fatalf("%v", got)
	}
	if w := do(e, http.MethodGet, base+"?days=7", ""); w.Code != http.StatusOK || f.usageDays != 7 {
		t.Fatalf("days=7: %d %d", w.Code, f.usageDays)
	}
	f.usage.Days = nil
	if w := do(e, http.MethodGet, base, ""); !strings.Contains(w.Body.String(), `"days":[]`) {
		t.Fatalf("空列表: %s", w.Body.String())
	}
}

func TestAdminRotate(t *testing.T) {
	f := &deliverySvc{adminOut: service.AdminRotateResult{UserEmail: "user@example.test"}}
	e := newEngine(f, true)
	path := "/v1/subscriptions/" + uuid.NewString() + "/rotate"
	// 原因选填（11-10 起前端不传）：空请求体照常换
	if w := do(e, http.MethodPost, path, `{}`); w.Code != http.StatusOK || f.adminReason != "" {
		t.Fatalf("不填原因: %d reason=%q", w.Code, f.adminReason)
	}
	w := do(e, http.MethodPost, path, `{"reason":"  用户说链接泄露了  "}`)
	if w.Code != http.StatusOK || f.adminReason != "用户说链接泄露了" {
		t.Fatalf("%d reason=%q", w.Code, f.adminReason)
	}
	got := decMap(t, w)
	sameKeys(t, got, "old_revoked", "user_email")
	if got["old_revoked"] != true || got["user_email"] != "user@example.test" {
		t.Fatalf("%v", got)
	}
	if w := do(e, http.MethodPost, "/v1/subscriptions/not-a-uuid/rotate", `{"reason":"用户说链接泄露了"}`); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id: %d", w.Code)
	}
}

// 后台查看订阅地址：原因选填、超过 200 字被拒，成功响应只含 user_email 与 url 且禁缓存，坏 id 回 404，没有有效凭据回 404。
func TestAdminReveal(t *testing.T) {
	f := &deliverySvc{revealOut: service.AdminRevealResult{UserEmail: "user@example.test", URL: "https://panel.example.test/p/tok"}}
	e := newEngine(f, true)
	path := "/v1/subscriptions/" + uuid.NewString() + "/reveal"
	if w := do(e, http.MethodPost, path, `{"reason":"`+strings.Repeat("长", 201)+`"}`); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("原因超过 200 字: %d", w.Code)
	}
	if f.adminReason != "" {
		t.Fatalf("原因被拒后不该调到服务: %q", f.adminReason)
	}
	// 原因可不填：直接放行，传给服务的是空串（服务层补缺省说明）
	if w := do(e, http.MethodPost, path, `{}`); w.Code != http.StatusOK || f.adminReason != "" {
		t.Fatalf("不填原因: %d reason=%q", w.Code, f.adminReason)
	}
	w := do(e, http.MethodPost, path, `{"reason":"  排查用户连不上  "}`)
	if w.Code != http.StatusOK || f.adminReason != "排查用户连不上" {
		t.Fatalf("%d reason=%q", w.Code, f.adminReason)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q，含令牌的响应必须禁缓存", cc)
	}
	got := decMap(t, w)
	sameKeys(t, got, "url", "user_email", "import_open_until")
	if got["url"] != "https://panel.example.test/p/tok" || got["user_email"] != "user@example.test" {
		t.Fatalf("%v", got)
	}
	if w := do(e, http.MethodPost, "/v1/subscriptions/not-a-uuid/reveal", `{"reason":"排查用户连不上"}`); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id: %d", w.Code)
	}

	f.revealErr = service.ErrNotFound
	if w := do(e, http.MethodPost, path, `{"reason":"排查用户连不上"}`); w.Code != http.StatusNotFound {
		t.Fatalf("已吊销（没有有效凭据）: %d", w.Code)
	}
}

// 用户端换链接限频：同一份第二次被 10 分钟间隔拦下，文案写明分钟数；另一份不受影响。
func TestRotateLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	user := uuid.New()
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	pass := func(c *gin.Context) { c.Next() }
	kit := route.Kit{
		RequireAuth: func(c *gin.Context) { authn.Set(c, authn.Principal{UserID: user}); c.Next() },
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	}
	f := &deliverySvc{rotateURL: "https://panel.example.test/p/new"}
	New(f, ratelimit.New(rdb), 60).RegisterPublic(e.Group("/v1"), kit)

	sub := "/v1/me/subscriptions/" + uuid.NewString() + "/rotate"
	if w := do(e, http.MethodPost, sub, ""); w.Code != http.StatusOK {
		t.Fatalf("第一次: %d body=%s", w.Code, w.Body.String())
	}
	w := do(e, http.MethodPost, sub, "")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("第二次: %d body=%s", w.Code, w.Body.String())
	}
	msg, _ := decMap(t, w)["error"].(map[string]any)["message"].(string)
	if msg != "操作太频繁，请 10 分钟后再试" {
		t.Fatalf("文案 %q", msg)
	}
	if w := do(e, http.MethodPost, "/v1/me/subscriptions/"+uuid.NewString()+"/rotate", ""); w.Code != http.StatusOK {
		t.Fatalf("另一份: %d", w.Code)
	}
	// 同一份换个 id 写法（大写、带花括号）仍是同一个限频键
	id := uuid.New()
	if w := do(e, http.MethodPost, "/v1/me/subscriptions/"+id.String()+"/rotate", ""); w.Code != http.StatusOK {
		t.Fatalf("第三份第一次: %d", w.Code)
	}
	for _, alias := range []string{strings.ToUpper(id.String()), "{" + id.String() + "}"} {
		if w := do(e, http.MethodPost, "/v1/me/subscriptions/"+alias+"/rotate", ""); w.Code != http.StatusTooManyRequests {
			t.Fatalf("写法 %s 应被同一个间隔拦下: %d", alias, w.Code)
		}
	}
	// 坏 id 直接 404，不进限流
	if w := do(e, http.MethodPost, "/v1/me/subscriptions/not-a-uuid/rotate", ""); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id: %d", w.Code)
	}
}

// 认证之后的 Unavailable（读库、取线路）回伪装页；只有「分发没装配」回 503。
func TestSubscribeUnavailableOnlyWhenUnwired(t *testing.T) {
	f := &deliverySvc{pullErr: errs.New(errs.Unavailable)}
	w := do(rootEngine(f), http.MethodGet, "/a1b2c3d4e5f6/0123456789abcdef", "")
	if w.Code != http.StatusNotFound || w.Body.String() != decoyPage {
		t.Fatalf("其它 Unavailable 应回伪装页: %d %q", w.Code, w.Body.String())
	}
	f.pullErr = service.ErrDeliveryUnavailable
	if w := do(rootEngine(f), http.MethodGet, "/a1b2c3d4e5f6/0123456789abcdef", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("没装配应回 503: %d", w.Code)
	}
}

// 拉取按来源 IP 限流：超过每分钟上限回 429。
func TestSubscribeIPLimit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	f := &deliverySvc{pullErr: service.ErrPullDenied}
	New(f, ratelimit.New(rdb), 2).RegisterRoot(e)
	for i := 0; i < 2; i++ {
		if w := do(e, http.MethodGet, "/a1b2c3d4e5f6/0123456789abcdef", ""); w.Code != http.StatusNotFound {
			t.Fatalf("第 %d 次: %d", i+1, w.Code)
		}
	}
	if w := do(e, http.MethodGet, "/a1b2c3d4e5f6/0123456789abcdef", ""); w.Code != http.StatusTooManyRequests {
		t.Fatalf("第 3 次应被限流: %d", w.Code)
	}
}

// 不限量（Total 为 0）不写 total，免得客户端画成「0B / 0B」。
func TestSubscribeUnlimitedOmitsTotal(t *testing.T) {
	f := &deliverySvc{pullRes: service.PullResult{
		Body:        []byte("x"),
		ContentType: "text/plain; charset=utf-8",
		Userinfo:    service.Userinfo{Download: 5, Expire: 1700000000},
	}}
	w := do(rootEngine(f), http.MethodGet, "/a1b2c3d4e5f6/tok", "")
	if got := w.Header().Get("Subscription-Userinfo"); got != "upload=0; download=5; expire=1700000000" {
		t.Fatalf("不限量不该有 total: %q", got)
	}
}

func (f *deliverySvc) PathPrefix(context.Context) (string, error) { return "a1b2c3d4e5f6", nil }

// 旧版（Xboard）订阅地址，开关打开时：补上配置的前缀后走同一条拉取，查询串里的 flag 照常当客户端类型。
func TestLegacySubscribePathFillsPrefix(t *testing.T) {
	f := &deliverySvc{legacyOn: true, pullRes: service.PullResult{Body: []byte("proxies: []\n"), ContentType: "text/yaml; charset=utf-8"}}
	w := do(rootEngine(f), http.MethodGet, "/api/v1/client/subscribe?token=0123456789abcdef0123456789abcdef&flag=meta", "")
	if w.Code != http.StatusOK || w.Body.String() != "proxies: []\n" {
		t.Fatalf("%d body=%q", w.Code, w.Body.String())
	}
	if f.pullReq.Prefix != "a1b2c3d4e5f6" || f.pullReq.Token != "0123456789abcdef0123456789abcdef" || f.pullReq.Target != "meta" {
		t.Fatalf("拉取请求：%+v", f.pullReq)
	}
}

// 开关打开后，没有令牌、令牌超长：回与失败同形的伪装 404，不进拉取。
func TestLegacySubscribePathRejectsBadToken(t *testing.T) {
	for _, path := range []string{
		"/api/v1/client/subscribe",
		"/api/v1/client/subscribe?token=",
		"/api/v1/client/subscribe?token=" + strings.Repeat("a", legacyMaxToken+1),
	} {
		f := &deliverySvc{legacyOn: true}
		w := do(rootEngine(f), http.MethodGet, path, "")
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "Not Found") {
			t.Fatalf("%s：%d %q", path, w.Code, w.Body.String())
		}
		if f.pullReq.Token != "" {
			t.Fatalf("%s 不该进拉取", path)
		}
	}
}

func (f *deliverySvc) AdminTerminate(_ context.Context, _ uuid.UUID, reason string) (service.AdminRotateResult, error) {
	f.adminReason = reason
	return f.adminOut, f.revealErr
}

// 后台终止订阅：原因选填（空请求体照常终止），成功响应只含 terminated 与 user_email，已终止的回 409，坏 id 回 404。
func TestAdminTerminate(t *testing.T) {
	f := &deliverySvc{adminOut: service.AdminRotateResult{UserEmail: "user@example.test"}}
	e := newEngine(f, true)
	path := "/v1/subscriptions/" + uuid.NewString() + "/terminate"
	if w := do(e, http.MethodPost, path, `{}`); w.Code != http.StatusOK || f.adminReason != "" {
		t.Fatalf("不填原因: %d reason=%q", w.Code, f.adminReason)
	}
	w := do(e, http.MethodPost, path, `{"reason":"  用户退出，后台终止  "}`)
	if w.Code != http.StatusOK || f.adminReason != "用户退出，后台终止" {
		t.Fatalf("%d reason=%q", w.Code, f.adminReason)
	}
	got := decMap(t, w)
	sameKeys(t, got, "terminated", "user_email")
	if got["terminated"] != true || got["user_email"] != "user@example.test" {
		t.Fatalf("%v", got)
	}
	f.revealErr = service.ErrAlreadyTerminated
	if w := do(e, http.MethodPost, path, `{"reason":"重复终止同一份订阅"}`); w.Code != http.StatusConflict {
		t.Fatalf("已终止应 409: %d", w.Code)
	}
	if w := do(e, http.MethodPost, "/v1/subscriptions/not-a-uuid/terminate", `{"reason":"用户退出，后台终止"}`); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id: %d", w.Code)
	}
}

// blockGuard 拦一个令牌，记下防御中心收到的令牌。
type blockGuard struct {
	blocked    string
	seen       []string
	deliveries int
	pages      int // 走 CheckImportPage 的次数
}

func (g *blockGuard) decide(token string) string {
	g.seen = append(g.seen, token)
	if token == g.blocked {
		return guardBlock
	}
	return ""
}
func (g *blockGuard) Check(_ context.Context, _, _, _, token string) string { return g.decide(token) }
func (g *blockGuard) CheckPull(_ context.Context, _, _, token string) (string, func()) {
	return g.decide(token), func() { g.deliveries++ }
}
func (g *blockGuard) CheckImportPage(ctx context.Context, ip, ua, token string) (string, func()) {
	g.pages++
	return g.CheckPull(ctx, ip, ua, token)
}
func (g *blockGuard) NoteDenied(context.Context, string, string)        {}
func (g *blockGuard) NoteProbe(context.Context, string, string, string) {}

// 拉黑的令牌加上客户端扩展名（.yaml、.json）也照样被拦：交给防御中心的令牌与认证一样先去掉扩展名，
// 否则黑名单、每令牌额度与泄露检测按哈希算，加个扩展名就成了另一个令牌。
func TestGuardSeesTokenWithoutExtension(t *testing.T) {
	tok := strings.Repeat("cd", 16)
	for _, path := range []string{"/a1b2c3d4e5f6/" + tok + ".yaml", "/a1b2c3d4e5f6/" + tok + ".json", "/a1b2c3d4e5f6/" + tok} {
		f := &deliverySvc{pullRes: service.PullResult{Body: []byte("x"), ContentType: "text/plain; charset=utf-8"}}
		g := &blockGuard{blocked: tok}
		gin.SetMode(gin.TestMode)
		e := gin.New()
		e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
		h := New(f, nil, 0)
		h.UseGuard(g)
		h.RegisterRoot(e)
		do(e, http.MethodGet, path, "")
		if len(g.seen) != 1 || g.seen[0] != tok || f.pullReq.Token != "" {
			t.Fatalf("%s：防御中心收到 %v，进了拉取 %q", path, g.seen, f.pullReq.Token)
		}
	}
}

// 浏览器打开订阅链接看导入页时走 CheckImportPage（不按链接预览拒收，聊天软件里点开的人要能看到导入页）；
// App 拉订阅正文照旧走 CheckPull。两边用的是 subscribe 分支的同一个判断。
func TestGuardChecksImportPageSeparately(t *testing.T) {
	tok := strings.Repeat("ef", 16)
	wechat := "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148 MicroMessenger/8.0.50"
	cases := []struct {
		name, ua, accept string
		pages            int
	}{
		{"微信里点开链接", wechat, "text/html,application/xhtml+xml", 1},
		{"App 拉订阅", "clash-verge/v2.5.8", "*/*", 0},
		{"带 target 的浏览器请求要正文", wechat, "text/html", 0},
	}
	for _, c := range cases {
		f := &deliverySvc{pullRes: service.PullResult{Body: []byte("x"), ContentType: "text/plain; charset=utf-8"}}
		g := &blockGuard{blocked: tok}
		gin.SetMode(gin.TestMode)
		e := gin.New()
		e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
		h := New(f, nil, 0)
		h.UseGuard(g)
		if err := h.UseImportPage([]byte(importShellFixture)); err != nil {
			t.Fatal(err)
		}
		h.RegisterRoot(e)
		path := "/a1b2c3d4e5f6/" + tok
		if strings.HasPrefix(c.name, "带 target") {
			path += "?target=clash"
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("User-Agent", c.ua)
		req.Header.Set("Accept", c.accept)
		e.ServeHTTP(httptest.NewRecorder(), req)
		if len(g.seen) != 1 || g.pages != c.pages {
			t.Fatalf("%s：判定 %d 次，其中导入页 %d 次，想要导入页 %d 次", c.name, len(g.seen), g.pages, c.pages)
		}
	}
}

func TestGuardDeliveryOnlyForSubscriptionResponses(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, tc := range []struct {
		result             service.PullResult
		err                error
		status, deliveries int
	}{
		{service.PullResult{Body: []byte("x"), ContentType: "text/plain"}, nil, 200, 1},
		{service.PullResult{NotModified: true}, nil, 304, 1},
		{service.PullResult{}, service.ErrImportClosed, 404, 0},
		{service.PullResult{}, service.ErrPullDenied, 404, 0},
		{service.PullResult{}, errors.New("pull failed"), 404, 0},
	} {
		g := &blockGuard{}
		e := gin.New()
		e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
		h := New(&deliverySvc{pullRes: tc.result, pullErr: tc.err}, nil, 0)
		h.UseGuard(g)
		h.RegisterRoot(e)
		w := do(e, http.MethodGet, "/a1b2c3d4e5f6/"+strings.Repeat("ab", 16)+".yaml", "")
		if w.Code != tc.status || g.deliveries != tc.deliveries {
			t.Fatalf("%v：响应 %d，确认 %d 次，想要 %d 和 %d 次", tc.err, w.Code, g.deliveries, tc.status, tc.deliveries)
		}
	}
}

// denyCounter 记防御中心收到几次「猜令牌」。
type denyCounter struct {
	blockGuard
	denied int
}

func (g *denyCounter) NoteDenied(context.Context, string, string) { g.denied++ }

// 订阅导入限时窗外（ErrImportClosed）对外同样伪装 404，但令牌是对的，不能记成猜令牌（否则 App 窗外自动更新会触发自动封禁）；
// 真猜错令牌（ErrPullDenied）照旧记。
func TestImportClosedNotCountedAsGuess(t *testing.T) {
	tok := strings.Repeat("ef", 16)
	for _, c := range []struct {
		err    error
		denied int
	}{{service.ErrImportClosed, 0}, {service.ErrPullDenied, 1}} {
		g := &denyCounter{}
		gin.SetMode(gin.TestMode)
		e := gin.New()
		e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
		h := New(&deliverySvc{pullErr: c.err}, nil, 0)
		h.UseGuard(g)
		h.RegisterRoot(e)
		w := do(e, http.MethodGet, "/a1b2c3d4e5f6/"+tok, "")
		if w.Code != http.StatusNotFound || g.denied != c.denied {
			t.Fatalf("%v：状态 %d，猜令牌计数 %d，想要 404 与 %d", c.err, w.Code, g.denied, c.denied)
		}
	}
}
