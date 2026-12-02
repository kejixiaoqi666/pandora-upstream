package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 装配走通：真 audit 读注册记录；测试环境没有 IP 库，归属地都查不到，境外为 0、全进「查不到」。
func TestPGOverseasSignups(t *testing.T) {
	e, ctx, _ := opsEnv(t)
	_, _, _, _, _, actx := riskUsers(t, e, ctx, "ovs", "203.0.113.66")
	rep, err := e.svc.OverseasSignups(actx, "7d")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Window != OverseasWindow7d || rep.Overseas != 0 || rep.Items == nil || rep.Countries == nil {
		t.Fatalf("rep %+v", rep)
	}
	if rep.Unknown > rep.Registered {
		t.Fatalf("unknown=%d registered=%d", rep.Unknown, rep.Registered)
	}
	if _, err := e.svc.OverseasSignups(actx, "1y"); codeOf(err) != errs.ValidationFailed {
		t.Fatalf("window: %v", err)
	}
	if _, err := e.svc.OverseasSignups(ctx, ""); err == nil {
		t.Fatal("没登录也能看")
	}
}
