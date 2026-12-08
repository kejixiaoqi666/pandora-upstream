package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// 测试连通：用已保存的密钥被网关拒绝时 ok=false 并带网关原话；表单里新填的密钥不落库就能测通；
// 改了站点地址又没给新密钥回 422（已保存的密钥不发去新地址）；每次测试记一条审计，不带密钥。
func TestTestProviderUsesSavedOrUnsavedValues(t *testing.T) {
	e, ctx := newEnv(t)
	var gotAuth []string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		if !strings.HasPrefix(r.URL.Path, "/api/v1/stores/store-1/invoices") {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "token good-api-key-1234" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"code":"unauthenticated","message":"Authentication is required for accessing this endpoint"}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer gw.Close()

	code := "bt-" + uuid.New().String()[:8]
	settings := ProviderSettings{
		DisplayName: "BTCPay", BaseURL: gw.URL, AllowPrivateHost: true, MerchantID: "store-1",
		Key: "stale-api-key-0000", WebhookSecret: "fake-hook-1",
	}
	if _, err := e.svc.CreateProvider(ctx, CreateProviderInput{Code: code, Adapter: AdapterBTCPay, ProviderSettings: settings}); err != nil {
		t.Fatal(err)
	}

	res, err := e.svc.TestProvider(ctx, code, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.OK || res.GatewayMessage != "Authentication is required for accessing this endpoint" || !strings.Contains(res.Reason, "HTTP 401") {
		t.Fatalf("旧密钥应测不通并带网关原话: %+v", res)
	}
	if strings.Contains(res.Reason, "127.0.0.1") || strings.Contains(res.Reason, "btcpay:") {
		t.Fatalf("原因里不应有地址与适配器前缀: %q", res.Reason)
	}

	unsaved := settings
	unsaved.Key, unsaved.WebhookSecret = "good-api-key-1234", ""
	if res, err = e.svc.TestProvider(ctx, code, &unsaved); err != nil || !res.OK || res.Reason != "" {
		t.Fatalf("新填的密钥应测通: %+v err=%v", res, err)
	}
	if gotAuth[len(gotAuth)-1] != "token good-api-key-1234" {
		t.Fatalf("应带表单里的新密钥: %q", gotAuth[len(gotAuth)-1])
	}
	if rec, err := e.svc.loadProvider(ctx, code); err != nil || rec.Creds.Key != "stale-api-key-0000" {
		t.Fatalf("测试不应改存下的密钥: err=%v", err)
	}

	moved := settings
	moved.Key, moved.BaseURL = "", "https://btcpay2.example.com"
	calls := len(gotAuth)
	_, err = e.svc.TestProvider(ctx, code, &moved)
	if ee := errs.As(err); ee == nil || ee.Code != errs.ValidationFailed || ee.Fields["key"] == "" || len(gotAuth) != calls {
		t.Fatalf("改了地址没给新密钥应 422 key 且不发请求: %v", err)
	}

	var n int
	var leaked bool
	if err := e.row(ctx, `SELECT count(*), bool_or(data::text LIKE '%api-key%') FROM audit_events
		WHERE action = 'payment_provider.test' AND resource_id = (SELECT id FROM payment_providers WHERE code = ?)`, code).Scan(&n, &leaked); err != nil {
		t.Fatal(err)
	}
	if n != 2 || leaked {
		t.Fatalf("两次真发出的测试各记一条审计且不带密钥: n=%d leaked=%v", n, leaked)
	}
}

// 线下渠道没有接口可测，回 409。
func TestTestProviderOfflineConflict(t *testing.T) {
	e, ctx := newEnv(t)
	_, err := e.svc.TestProvider(ctx, OfflineProviderCode, nil)
	if ee := errs.As(err); ee == nil || ee.Code != errs.Conflict {
		t.Fatalf("线下渠道应 409: %v", err)
	}
}

// 定时连通测试：只测启用且收新单的在线渠道，用已保存的配置；连不上的带原因；凭据不全的（替身渠道没有商户号）不发请求、直接算没连通；不记审计。
func TestPingAcceptingProvidersPG(t *testing.T) {
	e, ctx := newEnv(t)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "token good-api-key-1234" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"bad key"}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer gw.Close()

	suffix := uuid.New().String()[:8]
	mk := func(name, key string, enabled, accepting bool) string {
		t.Helper()
		code := name + "-" + suffix
		s := ProviderSettings{DisplayName: name, BaseURL: gw.URL, AllowPrivateHost: true, MerchantID: "store-1", Key: key, WebhookSecret: "fake-hook-1"}
		if _, err := e.svc.CreateProvider(ctx, CreateProviderInput{Code: code, Adapter: AdapterBTCPay, ProviderSettings: s}); err != nil {
			t.Fatal(err)
		}
		if err := e.exec(ctx, `UPDATE payment_providers SET enabled = ?, accepting_new = ? WHERE code = ?`, enabled, accepting, code); err != nil {
			t.Fatal(err)
		}
		return code
	}
	good := mk("good", "good-api-key-1234", true, true)
	bad := mk("bad", "stale-api-key-0000", true, true)
	mk("off", "stale-api-key-0000", false, false)
	mk("paused", "stale-api-key-0000", true, false)
	fake := e.mkFakeProvider(t, ctx, fakeCodePrefix+suffix)

	res, err := e.svc.PingAcceptingProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]ProviderPing{}
	for _, r := range res {
		if strings.HasSuffix(r.Code, suffix) {
			got[r.Code] = r
		}
	}
	if len(got) != 3 {
		t.Fatalf("只该列启用且收新单的三个：%+v", got)
	}
	if r := got[good]; !r.OK || r.Reason != "" || r.DisplayName != "good" {
		t.Fatalf("好渠道应连通：%+v", r)
	}
	if r := got[bad]; r.OK || !strings.Contains(r.Reason, "HTTP 401") || strings.Contains(r.Reason, "127.0.0.1") {
		t.Fatalf("坏密钥应没连通、原因不带地址：%+v", r)
	}
	if r := got[fake.Code]; r.OK || r.Reason != "渠道凭据不全" {
		t.Fatalf("凭据不全应直接算没连通：%+v", r)
	}
	if n := e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = 'payment_provider.test'`); n != 0 {
		t.Fatalf("定时测试不记审计，得 %d 条", n)
	}
}

// 在线收款节奏：只数窗口 (since, until] 里在线渠道的收款，线下收款不算（算了会把 20 小时的空档切成两段）。时间放在 2001 年，避开别的用例的数据。
func TestOnlinePaymentRhythmPG(t *testing.T) {
	e, ctx := newEnv(t)
	user := e.mkUser(t, ctx)
	online := e.mkFakeProvider(t, ctx, fakeCodePrefix+uuid.New().String()[:8])
	var offline uuid.UUID
	if err := e.row(ctx, `SELECT id FROM payment_providers WHERE code = 'offline'`).Scan(&offline); err != nil {
		t.Fatal(err)
	}
	at := func(day, hour int) time.Time { return time.Date(2001, 1, day, hour, 0, 0, 0, time.UTC) }
	pay := func(provider uuid.UUID, paidAt time.Time) {
		t.Helper()
		order, _ := e.mkOrder(t, ctx, user)
		if err := e.exec(ctx, `INSERT INTO payments (order_id, user_id, provider_id, provider_payment_id, amount, paid_at) VALUES (?, ?, ?, ?, 9.90, ?)`,
			order, user, provider, uuid.NewString(), paidAt); err != nil {
			t.Fatal(err)
		}
	}
	since, until := at(1, 0), at(15, 0)
	pay(online.ID, at(1, 0))  // 等于 since，不算（否则空档是 24 小时）
	pay(online.ID, at(2, 0))  //
	pay(online.ID, at(2, 5))  // 空档 5 小时
	pay(offline, at(2, 12))   // 线下，不算
	pay(online.ID, at(3, 1))  // 空档 20 小时
	pay(online.ID, at(3, 2))  // 空档 1 小时
	pay(online.ID, at(15, 1)) // 晚于 until，不算

	r, err := e.svc.OnlinePaymentRhythm(ctx, since, until)
	if err != nil {
		t.Fatal(err)
	}
	if r.Count != 4 || r.LastAt == nil || !r.LastAt.Equal(at(3, 2)) || r.MaxGap != 20*time.Hour {
		t.Fatalf("节奏：%+v（想要 4 笔、最近一笔 1 月 3 日 2 时、最长空档 20 小时）", r)
	}

	empty, err := e.svc.OnlinePaymentRhythm(ctx, at(20, 0), at(21, 0))
	if err != nil || empty.Count != 0 || empty.LastAt != nil || empty.MaxGap != 0 {
		t.Fatalf("没有收款：%+v err=%v", empty, err)
	}
}
