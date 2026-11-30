package app

import (
	"context"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"go.uber.org/zap"
)

// pandora admin disable-captcha 在没有登录主体的命令行里也能写（含审计）；只清服务商，站点密钥与 secret 保留。
func TestDisableCaptchaKeepsKeys(t *testing.T) {
	d := testkit.DB(t)
	_, rdb := testkit.Redis(t)
	r := &runtime{cfg: testConfig(t), log: zap.NewNop(), db: d, redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	ctx := context.Background()

	before, err := svc.settings.Signup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		secretBefore := "" // 空串表示删除
		if before.HasCaptchaSecret {
			secretBefore = before.CaptchaSecret
		}
		restore := settingssvc.SignupUpdate{CaptchaProvider: &before.CaptchaProvider, CaptchaSiteKey: &before.CaptchaSiteKey, CaptchaSecret: &secretBefore}
		if err := svc.settings.SetSignup(context.Background(), restore); err != nil {
			t.Errorf("restore signup: %v", err)
		}
	})

	provider, site, secret := settingssvc.CaptchaTurnstile, "site-key-test", "secret-test"
	if err := svc.settings.SetSignup(ctx, settingssvc.SignupUpdate{CaptchaProvider: &provider, CaptchaSiteKey: &site, CaptchaSecret: &secret}); err != nil {
		t.Fatal(err)
	}
	if err := disableCaptcha(ctx, svc); err != nil {
		t.Fatalf("disable-captcha: %v", err)
	}
	got, err := svc.settings.Signup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.CaptchaEnabled() || got.CaptchaSiteKey != site || !got.HasCaptchaSecret || got.CaptchaSecret != secret {
		t.Fatalf("after disable: provider=%q site=%q hasSecret=%v secretKept=%v",
			got.CaptchaProvider, got.CaptchaSiteKey, got.HasCaptchaSecret, got.CaptchaSecret == secret)
	}
	// 再关一次是幂等的（没有改动不报错）
	if err := disableCaptcha(ctx, svc); err != nil {
		t.Fatalf("second disable: %v", err)
	}
}
