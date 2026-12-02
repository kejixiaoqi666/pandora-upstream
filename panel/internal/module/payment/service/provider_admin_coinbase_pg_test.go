package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

// Coinbase Commerce 没有商户号：只要 API Key 与 Webhook 密钥，留空的接口地址落成官方地址。
func TestCreateCoinbaseProviderWithoutMerchantID(t *testing.T) {
	e, ctx := newEnv(t)
	code := "cb-" + uuid.New().String()[:8]
	_, err := e.svc.CreateProvider(ctx, CreateProviderInput{
		Code:    code,
		Adapter: AdapterCoinbase,
		ProviderSettings: ProviderSettings{
			DisplayName:   "Coinbase",
			Key:           "fake-api-key",
			WebhookSecret: "fake-hook-secret",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	views, err := e.svc.ListProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v := findProvider(t, views, code)
	if v.Adapter != AdapterCoinbase || !v.HasCredentials || !v.HasWebhookSecret || v.BaseURL != "https://api.commerce.coinbase.com" {
		t.Fatalf("view %+v", v)
	}
	// 后台列表把凭据明文回显（用户 2026-11-05 定，编辑弹窗打开就填好）
	if v.Key != "fake-api-key" || v.WebhookSecret != "fake-hook-secret" || v.MerchantID != "" {
		t.Fatalf("列表应回显凭据: %+v", v)
	}
	if v.AcceptingNew || len(v.Methods) != 0 {
		t.Fatalf("新建应暂停收新单且没有支付方式: %+v", v)
	}
	// 能从库里取出并构造出适配器（凭据封存与开封一致）
	rec, err := e.svc.loadProvider(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Creds.Key != "fake-api-key" || rec.Creds.WebhookSecret != "fake-hook-secret" || rec.Creds.MerchantID != "" {
		t.Fatalf("凭据开封不对")
	}
	if _, err := e.svc.buildAdapter(rec); err != nil {
		t.Fatalf("buildAdapter: %v", err)
	}
}

func TestCreateCoinbaseRequiresKeyAndWebhookSecret(t *testing.T) {
	e, ctx := newEnv(t)
	for name, in := range map[string]struct {
		key, secret, field string
	}{
		"缺 Webhook 密钥": {"k", "", "webhook_secret"},
		"缺 API Key":    {"", "s", "key"},
	} {
		_, err := e.svc.CreateProvider(ctx, CreateProviderInput{
			Code:             "cb-" + uuid.New().String()[:8],
			Adapter:          AdapterCoinbase,
			ProviderSettings: ProviderSettings{DisplayName: "Coinbase", Key: in.key, WebhookSecret: in.secret},
		})
		if err == nil {
			t.Fatalf("%s：期望校验失败", name)
		}
		if got := errs.As(err); got.Code != errs.ValidationFailed || got.Fields[in.field] == "" {
			t.Fatalf("%s：err=%v", name, err)
		}
	}
}

// 编辑时不填商户号不会被拦（Coinbase 本来就没有），改了接口地址必须重填 API Key（防止把现有密钥带去别的站点）。
func TestUpdateCoinbaseProvider(t *testing.T) {
	e, ctx := newEnv(t)
	code := "cb-" + uuid.New().String()[:8]
	if _, err := e.svc.CreateProvider(ctx, CreateProviderInput{
		Code: code, Adapter: AdapterCoinbase,
		ProviderSettings: ProviderSettings{DisplayName: "Coinbase", Key: "k1", WebhookSecret: "s1"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.UpdateProvider(ctx, code, ProviderSettings{DisplayName: "Coinbase 改名"}); err != nil {
		t.Fatalf("只改名称不该要求商户号: %v", err)
	}
	_, err := e.svc.UpdateProvider(ctx, code, ProviderSettings{DisplayName: "Coinbase", BaseURL: "https://elsewhere.example.test"})
	if err == nil {
		t.Fatal("改接口地址不重填 API Key 应被拒绝")
	}
	if got := errs.As(err); got.Fields["key"] == "" {
		t.Fatalf("应提示重填密钥: %v", err)
	}
	if _, err := e.svc.UpdateProvider(ctx, code, ProviderSettings{DisplayName: "Coinbase", BaseURL: "https://elsewhere.example.test", Key: "k2"}); err != nil {
		t.Fatalf("改地址并重填 API Key 应成功: %v", err)
	}
	rec, err := e.svc.loadProvider(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Creds.Key != "k2" || rec.Creds.WebhookSecret != "s1" {
		t.Fatalf("只换 API Key，Webhook 密钥应保留")
	}
}

// 易支付编辑：列表回显商户号与密钥，原样提交不算改了凭据；清空必填项不能保存。
func TestEpayCredentialsEchoedAndRequired(t *testing.T) {
	e, ctx := newEnv(t)
	code := "ep-" + uuid.New().String()[:8]
	settings := ProviderSettings{
		DisplayName: "易支付", BaseURL: "https://pay.example.com", SubmitPath: "/submit.php", APIPath: "/api.php",
		Methods: []string{"alipay", "wxpay"}, DefaultMethod: "alipay", MerchantID: "1001", Key: "secret-key-1",
	}
	if _, err := e.svc.CreateProvider(ctx, CreateProviderInput{Code: code, Adapter: AdapterEpay, ProviderSettings: settings}); err != nil {
		t.Fatal(err)
	}
	views, err := e.svc.ListProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	v := findProvider(t, views, code)
	if v.MerchantID != "1001" || v.Key != "secret-key-1" {
		t.Fatalf("列表应回显商户号与密钥: %+v", v)
	}
	// 弹窗把回显的值原样交回：没有凭据变化
	res, err := e.svc.UpdateProvider(ctx, code, settings)
	if err != nil {
		t.Fatal(err)
	}
	if res.CredentialsChanged {
		t.Fatalf("原样提交不应算改了凭据")
	}
	// 换了密钥才算改了，且回显的是新值
	settings.Key = "secret-key-2"
	if res, err = e.svc.UpdateProvider(ctx, code, settings); err != nil || !res.CredentialsChanged {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	views, _ = e.svc.ListProviders(ctx)
	if got := findProvider(t, views, code); got.Key != "secret-key-2" {
		t.Fatalf("回显的不是新密钥: %+v", got)
	}
}
