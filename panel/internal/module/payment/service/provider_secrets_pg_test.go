package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/google/uuid"
)

// 渠道列表给两项密钥的末 4 位与修改记录：建渠道的人记为两项的修改人；只改名称不动记录；
// 换了密钥只刷新密钥那一项，修改人是换的人，Webhook 密钥那项保留原来的。
func TestProviderSecretInfoTracksEditor(t *testing.T) {
	e, ctx := newEnv(t)
	creator, editor := uuid.New(), uuid.New()
	asCreator := authn.With(ctx, authn.Principal{UserID: creator, SessionID: "s1", Audience: authn.AudienceAdmin})
	asEditor := authn.With(ctx, authn.Principal{UserID: editor, SessionID: "s2", Audience: authn.AudienceAdmin})
	code := "si-" + uuid.New().String()[:8]
	settings := ProviderSettings{
		DisplayName: "BTCPay", BaseURL: "https://btcpay.example.com", MerchantID: "store-1",
		Key: "fake-api-key-0001", WebhookSecret: "fake-hook-9876",
	}
	if _, err := e.svc.CreateProvider(asCreator, CreateProviderInput{Code: code, Adapter: AdapterBTCPay, ProviderSettings: settings}); err != nil {
		t.Fatal(err)
	}
	list := func() ProviderView {
		t.Helper()
		views, err := e.svc.ListProviders(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return findProvider(t, views, code)
	}
	v := list()
	if v.Key == nil || v.Key.Last4 != "0001" || v.WebhookSecret == nil || v.WebhookSecret.Last4 != "9876" {
		t.Fatalf("末 4 位不对: key=%+v hook=%+v", v.Key, v.WebhookSecret)
	}
	if v.Key.UpdatedAt == nil || v.Key.UpdatedBy == nil || *v.Key.UpdatedBy != creator ||
		v.Key.UpdatedByEmail != "u-"+creator.String()[:8]+"@example.test" {
		t.Fatalf("建渠道应记修改人与时间: %+v", v.Key)
	}
	created := *v.Key.UpdatedAt

	settings.Key, settings.WebhookSecret, settings.DisplayName = "", "", "BTCPay 改名"
	if _, err := e.svc.UpdateProvider(asEditor, code, settings); err != nil {
		t.Fatal(err)
	}
	if v = list(); *v.Key.UpdatedBy != creator || !v.Key.UpdatedAt.Equal(created) {
		t.Fatalf("没动密钥不应改修改记录: %+v", v.Key)
	}

	settings.Key = "fake-api-key-0002"
	if _, err := e.svc.UpdateProvider(asEditor, code, settings); err != nil {
		t.Fatal(err)
	}
	v = list()
	if v.Key.Last4 != "0002" || *v.Key.UpdatedBy != editor {
		t.Fatalf("换密钥后应记新修改人: %+v", v.Key)
	}
	if *v.WebhookSecret.UpdatedBy != creator || v.WebhookSecret.Last4 != "9876" {
		t.Fatalf("Webhook 密钥没换，记录应保留: %+v", v.WebhookSecret)
	}
}
