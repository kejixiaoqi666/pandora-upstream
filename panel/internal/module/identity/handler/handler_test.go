package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/aegispanel/aegis/internal/module/subscription/contract"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/module/identity/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"
)

// fakeSvc 只实现用例用到的方法；其余方法走嵌入的 nil 接口，被调到会 panic（说明路由接错了）。
type fakeSvc struct {
	Service
	start       service.RegistrationStart
	lastFilter  service.UserFilter
	lastSort    service.UserSort
	lastPage    [2]int
	rows        []service.UserListItem
	changed     bool
	groupStatus []string
	lastSource  service.SignupSource
}

func (f *fakeSvc) CompleteRegistration(_ context.Context, _, _, _ string, src service.SignupSource) (service.User, error) {
	f.lastSource = src
	return service.User{ID: uuid.New(), Email: "a@b.co"}, nil
}

func (f *fakeSvc) SetGroupStatus(_ context.Context, id uuid.UUID, disabled bool) error {
	f.groupStatus = append(f.groupStatus, fmt.Sprintf("%s:%t", id, disabled))
	return nil
}

func (f *fakeSvc) StartRegistration(context.Context, string, string, string) (service.RegistrationStart, error) {
	return f.start, nil
}

func (f *fakeSvc) Profile(_ context.Context, id uuid.UUID) (service.Profile, error) {
	return service.Profile{ID: id, Email: "me@example.test", Status: "active",
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("x", 8*3600))}, nil
}

func (f *fakeSvc) ChangePassword(context.Context, string, string) error {
	f.changed = true
	return nil
}

func (f *fakeSvc) ListUsers(_ context.Context, fl service.UserFilter, srt service.UserSort, _, _ int) ([]service.UserListItem, int64, error) {
	f.lastFilter = fl
	f.lastSort = srt
	return f.rows, int64(len(f.rows)), nil
}

func (f *fakeSvc) UserInvitees(_ context.Context, id uuid.UUID, limit, offset int) ([]service.InviteeItem, int64, error) {
	f.lastPage = [2]int{limit, offset}
	name := "阿杰"
	return []service.InviteeItem{{ID: id, Email: "kid@example.test", DisplayName: &name, Status: "active",
		CreatedAt: time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC), BoundAt: time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC)}}, 41, nil
}

func (f *fakeSvc) AdminListGroups(context.Context) ([]service.Group, error) {
	return []service.Group{{
		ID:   uuid.MustParse("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"),
		Code: "default", Name: "默认", Description: "", Users: 1, Status: "active",
	}}, nil
}

func (f *fakeSvc) UserDetail(_ context.Context, id uuid.UUID) (service.UserDetail, error) {
	lim := int64(1_000_000_000)
	devLim := 3
	planMax := 5
	label := "我的订阅"
	periodStart := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	periodEnd := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	paidAt := time.Date(2026, 5, 15, 12, 0, 0, 0, time.UTC)
	subID := uuid.MustParse("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
	orderID := uuid.MustParse("cccccccc-cccc-4ccc-8ccc-cccccccccccc")
	prov := "offline"
	provName := "线下"
	sub := contract.AdminSub{
		ID: subID, Label: &label, PlanName: "基础套餐", PlanVersion: 2, Status: "active",
		PeriodStart: periodStart, PeriodEnd: periodEnd,
		Amount: decimal.RequireFromString("12.34"),
		Quotas: []contract.AdminQuota{{
			Metric: "traffic.bytes", Limit: &lim, Consumed: 42, Remaining: &lim,
		}},
		DeviceLimitOverride: &devLim, PlanMaxDevices: &planMax, OnlineDevices: 1,
	}
	current := sub
	return service.UserDetail{
		UserRow: service.UserRow{
			ID: id, Email: "u@example.test", Status: "active",
			GroupName: "默认",
			Balance:   decimal.RequireFromString("1.00"), SubscriptionCount: 1,
			Current: &current,
		},
		EmailVerified: true, IsAdmin: false, ReferralCount: 3, OrderCount: 7,
		Subscriptions: []contract.AdminSub{sub},
		RecentOrders: []service.AdminOrderRow{{
			ID: orderID, OrderNo: "ORD-1", UserEmail: "u@example.test", Kind: "new", Status: "paid",
			Total: decimal.RequireFromString("12.34"), Payable: decimal.RequireFromString("12.34"),
			Paid: decimal.RequireFromString("12.34"), BalanceApplied: decimal.Zero,
			CreatedAt: paidAt, PaidAt: &paidAt,
			ProviderCode: &prov, ProviderName: &provName,
			PlanName: "基础套餐", Interval: "month", IntervalCount: 1, ItemCount: 1, Manual: false,
		}},
		PaidTotal: decimal.RequireFromString("12.34"),
		Telegram:  &service.TelegramRef{Username: "testuser", BoundAt: paidAt},
	}, nil
}

// newEngine 建一个挂好 identity 路由的引擎；principal 非 nil 时模拟已登录。
func newEngine(svc Service, admin bool, p *authn.Principal) *gin.Engine {
	return newEngineWith(New(svc, nil, 0), admin, p)
}

func newEngineWith(h *Handler, admin bool, p *authn.Principal) *gin.Engine {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	if p != nil {
		e.Use(func(c *gin.Context) { authn.Set(c, *p); c.Next() })
	}
	pass := func(c *gin.Context) { c.Next() }
	kit := route.Kit{
		RequireAuth: pass,
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	}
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

func routesOf(e *gin.Engine) []string {
	var out []string
	for _, r := range e.Routes() {
		out = append(out, r.Method+" "+r.Path)
	}
	sort.Strings(out)
	return out
}

func TestRoutes(t *testing.T) {
	pub := routesOf(newEngine(&fakeSvc{}, false, nil))
	wantPub := []string{
		"GET /v1/me", "GET /v1/me/invite", "GET /v1/me/two-factor",
		"POST /v1/auth/password-reset/complete", "POST /v1/auth/password-reset/start",
		"POST /v1/auth/register/complete", "POST /v1/auth/register/start",
		"POST /v1/invite/visit", "POST /v1/me/device", "POST /v1/me/invite/codes",
		"POST /v1/me/password", "POST /v1/me/terms",
		"POST /v1/me/two-factor/disable", "POST /v1/me/two-factor/enable", "POST /v1/me/two-factor/recovery-codes", "POST /v1/me/two-factor/setup",
	}
	if strings.Join(pub, "\n") != strings.Join(wantPub, "\n") {
		t.Fatalf("用户端路由:\n%s", strings.Join(pub, "\n"))
	}
	adm := routesOf(newEngine(&fakeSvc{}, true, nil))
	wantAdm := []string{
		"DELETE /v1/user-groups/:id",
		"GET /v1/access-log", "GET /v1/access-log/export", "GET /v1/ip-clusters", "GET /v1/me/two-factor", "GET /v1/risk/overseas", "GET /v1/risk/rings",
		"GET /v1/trace/accounts", "GET /v1/trace/actions", "GET /v1/trace/clients", "GET /v1/trace/ips", "GET /v1/trace/reveal", "GET /v1/trace/subscribers",
		"GET /v1/user-groups", "GET /v1/users", "GET /v1/users/:id", "GET /v1/users/:id/audit-hits", "GET /v1/users/:id/invitees", "GET /v1/users/:id/node-access", "GET /v1/users/:id/profile", "GET /v1/users/:id/purge-preview", "GET /v1/users/:id/sub-fetches",
		"GET /v1/users/bulk/export", "GET /v1/users/bulk/generate/jobs",
		"GET /v1/users/bulk/generate/jobs/:id", "GET /v1/users/bulk/generate/jobs/:id/result",
		"POST /v1/ip-clusters/:key/disable-accounts", "POST /v1/ip-clusters/:key/review",
		"POST /v1/me/password",
		"POST /v1/me/two-factor/disable", "POST /v1/me/two-factor/enable", "POST /v1/me/two-factor/recovery-codes", "POST /v1/me/two-factor/setup",
		"POST /v1/trace/rules",
		"POST /v1/user-groups", "POST /v1/user-groups/:id",
		"POST /v1/user-groups/:id/status",
		"POST /v1/users",
		"POST /v1/users/:id/delete", "POST /v1/users/:id/email",
		"POST /v1/users/:id/group", "POST /v1/users/:id/note", "POST /v1/users/:id/purge", "POST /v1/users/:id/referrer",
		"POST /v1/users/:id/reset-password", "POST /v1/users/:id/status", "POST /v1/users/:id/two-factor/reset",
		"POST /v1/users/bulk/ban", "POST /v1/users/bulk/generate", "POST /v1/users/bulk/preview",
	}
	if strings.Join(adm, "\n") != strings.Join(wantAdm, "\n") {
		t.Fatalf("后台路由:\n%s", strings.Join(adm, "\n"))
	}
}

// 后台不分权限，但每条后台路由都必须挂 RequireAuth：未登录（或用户端主体，由引擎级 DomainGuard 拦成未登录）一律 401。
func TestAdminRoutesRequireAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := gin.New()
	e.Use(httpx.RequestID(zap.NewNop()), httpx.Errors())
	pass := func(c *gin.Context) { c.Next() }
	deny := func(c *gin.Context) { httpx.Fail(c, errs.New(errs.Unauthorized)) }
	New(&fakeSvc{}, nil, 0).RegisterAdmin(e.Group("/v1"), route.Kit{
		RequireAuth: deny,
		Idempotency: func(string) gin.HandlerFunc { return pass },
		Switch:      func(string) gin.HandlerFunc { return pass },
	})
	for _, r := range e.Routes() {
		path := strings.ReplaceAll(r.Path, ":id", uuid.NewString())
		w := do(e, r.Method, path, "")
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 未登录 status %d", r.Method, r.Path, w.Code)
		}
	}
}

func TestRegisterStartShape(t *testing.T) {
	exp := time.Date(2026, 5, 6, 7, 8, 9, 0, time.FixedZone("x", 8*3600))
	f := &fakeSvc{start: service.RegistrationStart{Token: "tok", ExpiresAt: exp, VerificationRequired: true}}
	w := do(newEngine(f, false, nil), http.MethodPost, "/v1/auth/register/start", `{"email":"a@b.co"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["registration_token"] != "tok" || got["expires_at"] != "2026-05-05T23:08:09Z" || got["verification_required"] != true {
		t.Fatalf("响应 %v", got)
	}
	if _, ok := got["dev_code"]; ok {
		t.Fatalf("dev_code 为空时不应输出: %v", got)
	}
	if got["message"] == "" {
		t.Fatal("缺 message")
	}
}

// 来源是客户端自报的参考：哪一项坏了都只记为空，注册照样成功（审查致命 1：之前超长渠道 422、坏时刻 400）
func TestRegisterCompleteToleratesBadSource(t *testing.T) {
	long := strings.Repeat("a", 40)
	for name, tc := range map[string]struct {
		source  string
		host    string
		channel string
		landed  bool
	}{
		"超长渠道、坏时刻": {`{"referrer_host":"x.example","channel":"` + long + `","landed_at":"bad"}`, "x.example", long, false},
		"好时刻":      {`{"channel":"tg","landed_at":"2026-12-01T08:00:00+08:00"}`, "", "tg", true},
		"不是对象":     {`"oops"`, "", "", false},
	} {
		f := &fakeSvc{}
		body := `{"registration_token":"tok","password":"x","source":` + tc.source + `}`
		w := do(newEngine(f, false, nil), http.MethodPost, "/v1/auth/register/complete", body)
		if w.Code != http.StatusCreated {
			t.Fatalf("%s: status %d %s", name, w.Code, w.Body)
		}
		if f.lastSource.ReferrerHost != tc.host || f.lastSource.Channel != tc.channel || (f.lastSource.LandedAt != nil) != tc.landed {
			t.Fatalf("%s: 交给 service 的来源 %+v", name, f.lastSource)
		}
	}
}

func TestMeShapeAndAuth(t *testing.T) {
	if w := do(newEngine(&fakeSvc{}, false, nil), http.MethodGet, "/v1/me", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("未登录 status %d", w.Code)
	}
	p := &authn.Principal{UserID: uuid.New(), SessionID: "s", Audience: authn.AudiencePublic}
	w := do(newEngine(&fakeSvc{}, false, p), http.MethodGet, "/v1/me", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	if strings.Contains(body, `"permissions"`) || !strings.Contains(body, `"created_at":"2026-01-01T19:04:05Z"`) ||
		!strings.Contains(body, `"terms_accepted_at":null`) ||
		!strings.Contains(body, `"user_id":"`+p.UserID.String()+`"`) {
		t.Fatalf("响应 %s", body)
	}
}

func TestChangePasswordReturnsOnlyOK(t *testing.T) {
	p := &authn.Principal{UserID: uuid.New(), SessionID: "s", Audience: authn.AudienceAdmin}
	f := &fakeSvc{}
	w := do(newEngine(f, true, p), http.MethodPost, "/v1/me/password", `{"old_password":"a","new_password":"b"}`)
	if w.Code != http.StatusOK || !f.changed || w.Body.String() != `{"ok":true}` {
		t.Fatalf("后台 status %d %s", w.Code, w.Body)
	}
	p.Audience = authn.AudiencePublic
	w = do(newEngine(f, false, p), http.MethodPost, "/v1/me/password", `{"old_password":"a","new_password":"b"}`)
	if w.Code != http.StatusOK || w.Body.String() != `{"ok":true}` {
		t.Fatalf("用户端 status %d %s", w.Code, w.Body)
	}
}

func TestListUsersQuery(t *testing.T) {
	f := &fakeSvc{}
	e := newEngine(f, true, nil)
	filter := url.QueryEscape(`{"status":["active","banned"],"group_id":"none","q":"abc"}`)
	w := do(e, http.MethodGet, "/v1/users?filter="+filter, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"users":[]`) {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if strings.Join(f.lastFilter.Statuses, "|") != "active|banned" || !f.lastFilter.NoGroup || f.lastFilter.Query != "abc" {
		t.Fatalf("筛选 %+v", f.lastFilter)
	}
	if w := do(e, http.MethodGet, "/v1/users?filter="+url.QueryEscape(`{"group_id":"bogus"}`), ""); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("坏 group_id status %d", w.Code)
	}
	// 排序：不带是注册时间、新的在前；dir=asc 才是从小到大，其它写法在绑定处就拒
	if f.lastSort.Key != "created" || !f.lastSort.Desc {
		t.Fatalf("缺省排序 %+v", f.lastSort)
	}
	if w := do(e, http.MethodGet, "/v1/users?dir=asc", ""); w.Code != http.StatusOK || f.lastSort.Key != "created" || f.lastSort.Desc {
		t.Fatalf("只给 dir=asc 应按注册时间升序：status %d，排序 %+v", w.Code, f.lastSort)
	}
	if w := do(e, http.MethodGet, "/v1/users?sort=balance&dir=asc", ""); w.Code != http.StatusOK || f.lastSort.Key != "balance" || f.lastSort.Desc {
		t.Fatalf("sort=balance&dir=asc：status %d，排序 %+v", w.Code, f.lastSort)
	}
	if w := do(e, http.MethodGet, "/v1/users?sort=expire", ""); w.Code != http.StatusOK || f.lastSort.Key != "expire" || !f.lastSort.Desc {
		t.Fatalf("只给 sort 时应降序：status %d，排序 %+v", w.Code, f.lastSort)
	}
	if w := do(e, http.MethodGet, "/v1/users?dir=up", ""); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("坏 dir status %d", w.Code)
	}
	if w := do(e, http.MethodGet, "/v1/users/not-a-uuid", ""); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id status %d", w.Code)
	}
	if w := do(e, http.MethodGet, "/v1/user-groups", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"groups":`) {
		t.Fatalf("用户组 status %d %s", w.Code, w.Body)
	}
}

// 改密接口按账号、按 IP 限流：每分钟 authPerMin 次，超出 429，用户端与后台都挂。
func TestMePasswordRateLimited(t *testing.T) {
	for _, admin := range []bool{false, true} {
		_, rdb := testkit.Redis(t)
		aud := authn.AudiencePublic
		if admin {
			aud = authn.AudienceAdmin
		}
		p := &authn.Principal{UserID: uuid.New(), SessionID: "s", Audience: aud}
		e := newEngineWith(New(&fakeSvc{}, ratelimit.New(rdb), 2), admin, p)
		for i := 0; i < 2; i++ {
			if w := do(e, http.MethodPost, "/v1/me/password", `{"old_password":"a","new_password":"b"}`); w.Code != http.StatusOK {
				t.Fatalf("admin=%v 第 %d 次 status %d %s", admin, i+1, w.Code, w.Body)
			}
		}
		if w := do(e, http.MethodPost, "/v1/me/password", `{"old_password":"a","new_password":"b"}`); w.Code != http.StatusTooManyRequests {
			t.Fatalf("admin=%v 第 3 次应 429，实际 %d", admin, w.Code)
		}
	}
}

func TestUserDetailStats(t *testing.T) {
	e := newEngine(&fakeSvc{}, true, nil)
	w := do(e, http.MethodGet, "/v1/users/"+uuid.NewString(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	got := decodeMap(t, w.Body.Bytes())
	stats, _ := got["stats"].(map[string]any)
	assertKeys(t, stats, "order_count", "paid_total", "referral_count")
	if stats["referral_count"] != float64(3) || stats["order_count"] != float64(7) {
		t.Fatalf("stats %v", stats)
	}
	if stats["paid_total"] != float64(1234) {
		t.Fatalf("paid_total %v", stats["paid_total"])
	}
}

func TestAdminUserJSONKeys(t *testing.T) {
	lim := int64(100)
	remaining := int64(140) // 上限 100、已用 10、又送 50
	devLim := 2
	periodEnd := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	withCurrent := uuid.MustParse("d1111111-1111-4111-8111-111111111111")
	noCurrent := uuid.MustParse("d2222222-2222-4222-8222-222222222222")
	curSub := &contract.AdminSub{
		ID: withCurrent, PlanName: "Pro", Status: "active", PeriodEnd: periodEnd,
		Quotas:              []contract.AdminQuota{{Metric: "traffic.bytes", Limit: &lim, Consumed: 10, Remaining: &remaining}},
		DeviceLimitOverride: &devLim, OnlineDevices: 2,
	}
	f := &fakeSvc{rows: []service.UserListItem{
		{UserRow: service.UserRow{
			ID: withCurrent, Email: "with@example.test", Status: "active",
			GroupName: "g", Balance: decimal.RequireFromString("9.99"),
			SubscriptionCount: 1, Current: curSub,
		}},
		{UserRow: service.UserRow{
			ID: noCurrent, Email: "none@example.test", Status: "active",
			GroupName: "g", Balance: decimal.Zero,
			SubscriptionCount: 0, Current: nil,
		}},
	}}
	e := newEngine(f, true, nil)

	w := do(e, http.MethodGet, "/v1/users", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list status %d %s", w.Code, w.Body)
	}
	list := decodeMap(t, w.Body.Bytes())
	users, _ := list["users"].([]any)
	if len(users) != 2 {
		t.Fatalf("users len %d", len(users))
	}
	rowKeys := []string{
		"id", "email", "display_name", "status", "group_name", "group_id",
		"created_at", "last_login_at", "subscription_count", "active_plan", "balance", "current_subscription",
	}
	// 列表行在通用行形状上多邀请人、邀请人数、后台备注（详情另有同名字段，不在通用行里）
	listKeys := append(append([]string{}, rowKeys...), "referrer", "invitee_count", "admin_note")
	for i, u := range users {
		m, _ := u.(map[string]any)
		assertKeys(t, m, listKeys...)
		if i == 0 {
			cs, _ := m["current_subscription"].(map[string]any)
			if cs == nil {
				t.Fatal("current_subscription 应有对象")
			}
			assertKeys(t, cs, "id", "plan_name", "status", "current_period_end", "permanent", "traffic", "device_limit", "online_devices", "is_trial")
			tr, _ := cs["traffic"].(map[string]any)
			assertKeys(t, tr, "limit", "consumed", "remaining")
			if tr["limit"] != float64(lim) || tr["remaining"] != float64(remaining) {
				t.Fatalf("送过流量的订阅：limit 仍是上限、remaining 含送的量，got %v", tr)
			}
			if m["balance"] != float64(999) {
				t.Fatalf("balance %v", m["balance"])
			}
		} else {
			if _, ok := m["current_subscription"]; !ok {
				t.Fatal("缺 current_subscription 键")
			}
			if m["current_subscription"] != nil {
				t.Fatalf("current_subscription 应为 null got %v", m["current_subscription"])
			}
		}
	}

	w = do(e, http.MethodGet, "/v1/users/"+withCurrent.String(), "")
	if w.Code != http.StatusOK {
		t.Fatalf("detail status %d %s", w.Code, w.Body)
	}
	det := decodeMap(t, w.Body.Bytes())
	detailExtra := []string{
		"email_verified", "is_admin", "referrer", "stats", "subscriptions", "recent_orders",
		"telegram", "admin_note", "deleted_at", "purged_before", "two_factor",
	}
	assertKeys(t, det, append(rowKeys, detailExtra...)...)
	stats, _ := det["stats"].(map[string]any)
	assertKeys(t, stats, "paid_total", "order_count", "referral_count")
	tg, _ := det["telegram"].(map[string]any)
	assertKeys(t, tg, "username", "bound_at")
	subs, _ := det["subscriptions"].([]any)
	s0, _ := subs[0].(map[string]any)
	assertKeys(t, s0,
		"id", "label", "plan_id", "plan_name", "plan_version", "status", "current_period_start", "current_period_end", "permanent",
		"amount", "quotas", "device_limit_override", "plan_max_devices", "traffic_override", "traffic_override_bytes", "plan_traffic_bytes", "throttle_override_kbps", "plan_throttle_kbps",
		"online_devices", "is_trial", "paused_at", "paused_by", "inactivity_exempt",
	)
	if s0["amount"] != float64(1234) {
		t.Fatalf("subscription amount %v", s0["amount"])
	}
	q0, _ := s0["quotas"].([]any)[0].(map[string]any)
	assertKeys(t, q0, "metric", "period", "limit", "consumed", "remaining")
	ordKeys := []string{
		"id", "order_no", "user_email", "kind", "status", "total_amount", "payable_amount",
		"paid_amount", "balance_applied", "created_at", "paid_at", "provider_code",
		"provider_name", "method", "plan_name", "interval", "interval_count", "item_count", "manual",
		"source", "source_detail",
	}
	ro, _ := det["recent_orders"].([]any)[0].(map[string]any)
	assertKeys(t, ro, ordKeys...)
	if ro["total_amount"] != float64(1234) {
		t.Fatalf("order total %v", ro["total_amount"])
	}

	w = do(e, http.MethodGet, "/v1/user-groups", "")
	if w.Code != http.StatusOK {
		t.Fatalf("groups status %d %s", w.Code, w.Body)
	}
	gr := decodeMap(t, w.Body.Bytes())
	groups, _ := gr["groups"].([]any)
	g0, _ := groups[0].(map[string]any)
	assertKeys(t, g0, "id", "code", "name", "description", "users", "status", "plans", "coupons", "exclusive_pools")
	if g0["status"] != "active" {
		t.Fatalf("group status %v", g0["status"])
	}
	ep, _ := g0["exclusive_pools"].([]any)
	if ep == nil {
		t.Fatal("exclusive_pools 不应为 null")
	}
	if len(ep) != 0 {
		t.Fatalf("exclusive_pools %v", ep)
	}
}

func TestSetUserGroupStatus(t *testing.T) {
	f := &fakeSvc{}
	e := newEngine(f, true, nil)

	// 成功启停
	w := do(e, http.MethodPost, "/v1/user-groups/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa/status", `{"disabled":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	resp := decodeMap(t, w.Body.Bytes())
	if resp["ok"] != true {
		t.Fatalf("want ok=true, got %v", resp["ok"])
	}
	wantCall := []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa:true"}
	if strings.Join(f.groupStatus, ",") != strings.Join(wantCall, ",") {
		t.Fatalf("groupStatus calls %v, want %v", f.groupStatus, wantCall)
	}

	// 缺少 disabled 字段期望 422
	w = do(e, http.MethodPost, "/v1/user-groups/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa/status", `{}`)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("want 422, got %d %s", w.Code, w.Body)
	}

	// 多余字段期望 400
	w = do(e, http.MethodPost, "/v1/user-groups/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa/status", `{"disabled":false,"x":1}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d %s", w.Code, w.Body)
	}

	// 路径 id 换成 not-a-uuid 期望 404
	w = do(e, http.MethodPost, "/v1/user-groups/not-a-uuid/status", `{"disabled":true}`)
	if w.Code != http.StatusNotFound {
		t.Fatalf("want 404, got %d %s", w.Code, w.Body)
	}
}

func TestUserInviteesRoute(t *testing.T) {
	f := &fakeSvc{}
	e := newEngine(f, true, nil)
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	w := do(e, http.MethodGet, "/v1/users/"+id+"/invitees", "")
	if w.Code != http.StatusOK || f.lastPage != [2]int{20, 0} {
		t.Fatalf("缺省分页应是 20/0：status %d %v %s", w.Code, f.lastPage, w.Body)
	}
	for _, want := range []string{`"total":41`, `"email":"kid@example.test"`, `"display_name":"阿杰"`, `"bound_at":"2026-05-02T00:00:00Z"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("响应缺 %s：%s", want, w.Body)
		}
	}
	if w := do(e, http.MethodGet, "/v1/users/"+id+"/invitees?limit=50&offset=100", ""); w.Code != http.StatusOK || f.lastPage != [2]int{50, 100} {
		t.Fatalf("分页参数 status %d %v", w.Code, f.lastPage)
	}
	if w := do(e, http.MethodGet, "/v1/users/not-a-uuid/invitees", ""); w.Code != http.StatusNotFound {
		t.Fatalf("坏 id status %d", w.Code)
	}
	if w := do(e, http.MethodGet, "/v1/users/"+id+"/invitees?limit=abc", ""); w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("坏 limit status %d", w.Code)
	}
}
