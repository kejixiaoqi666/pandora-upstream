package app

import (
	"context"
	"testing"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/testkit"
	"go.uber.org/zap"
)

// pandora admin guard-reset 在没有登录主体的命令行里也能写（含审计）：拦截回到监控，其余设置原样。
func TestGuardResetBackToMonitor(t *testing.T) {
	d := testkit.DB(t)
	_, rdb := testkit.Redis(t)
	r := &runtime{cfg: testConfig(t), log: zap.NewNop(), db: d, redis: rdb}
	svc, err := buildServices(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.close)
	ctx := context.Background()

	before, err := svc.security.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := svc.security.SaveSettings(context.Background(), before, "测试还原"); err != nil {
			t.Errorf("restore guard settings: %v", err)
		}
	})
	in := before
	in.Mode, in.SubIPPerMinute = securitysvc.ModeEnforce, 61
	if _, err := svc.security.SaveSettings(ctx, in, "测试开拦截"); err != nil {
		t.Fatal(err)
	}
	changed, err := svc.security.ResetToMonitor(ctx, "服务器本机执行 pandora admin guard-reset")
	if err != nil || !changed {
		t.Fatalf("guard-reset: changed=%v err=%v", changed, err)
	}
	got, err := svc.security.GetSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != securitysvc.ModeMonitor || got.SubIPPerMinute != 61 {
		t.Fatalf("after reset: mode=%q sub_ip_per_minute=%d", got.Mode, got.SubIPPerMinute)
	}
}
