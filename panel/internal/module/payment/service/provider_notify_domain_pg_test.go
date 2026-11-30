package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 渠道单独的通知域名：回调地址用它拼；不合格（带路径、http）被拒；留空沿用全局前缀。
func TestProviderNotifyDomain(t *testing.T) {
	e, ctx := newEnv(t)
	mk := func(code, nd string) error {
		_, err := e.svc.CreateProvider(ctx, CreateProviderInput{
			Code: code, Adapter: AdapterCoinbase,
			ProviderSettings: ProviderSettings{DisplayName: code, Key: "k", WebhookSecret: "w", NotifyDomain: nd},
		})
		return err
	}
	if err := mk("nd-a", "https://Pay-CB.example.com/"); err != nil {
		t.Fatal(err)
	}
	if err := mk("nd-b", ""); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"https://pay.example.com/x", "pay.example.com", "https://a.example.com?x=1"} {
		err := mk("nd-bad", bad)
		var ee *errs.Error
		if err == nil || !errors.As(err, &ee) || ee.Fields["notify_domain"] == "" {
			t.Fatalf("%q 应被拒: %v", bad, err)
		}
	}
	views, err := e.svc.ListProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a := findProvider(t, views, "nd-a")
	if a.NotifyDomain != "https://pay-cb.example.com" || !strings.HasPrefix(a.NotifyURL, "https://pay-cb.example.com/v1/webhooks/payments/") {
		t.Fatalf("单独域名没生效: %+v", a)
	}
	b := findProvider(t, views, "nd-b")
	if b.NotifyDomain != "" || strings.HasPrefix(b.NotifyURL, "https://pay-cb.example.com") {
		t.Fatalf("留空应沿用全局前缀: %+v", b)
	}
}
