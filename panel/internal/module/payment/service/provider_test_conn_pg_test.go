package service

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
