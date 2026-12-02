package service

import (
	"errors"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func wantErrCode(t *testing.T, err error, code errs.Code) {
	t.Helper()
	var ee *errs.Error
	if !errors.As(err, &ee) || ee.Code != code {
		t.Fatalf("err = %v，想要错误码 %s", err, code)
	}
}

func TestCoverHostsPG(t *testing.T) {
	env, ctx := newInvEnv(t)

	// 1. 设置 → 列表与 CoverHosts 一致；域名转小写、地址取规范写法
	got, err := env.svc.PutCoverHost(ctx, "203.0.113.10", "CDN.Example.org")
	if err != nil {
		t.Fatalf("PutCoverHost: %v", err)
	}
	if got.Address != "203.0.113.10" || got.CoverHost != "cdn.example.org" {
		t.Fatalf("写后: %+v", got)
	}
	if _, err := env.svc.PutCoverHost(ctx, "198.51.100.20", "edge.example.org"); err != nil {
		t.Fatalf("第二条: %v", err)
	}
	list, err := env.svc.ListCoverHosts(ctx)
	if err != nil || len(list) != 2 || list[0].Address != "198.51.100.20" || list[1].Address != "203.0.113.10" {
		t.Fatalf("列表: %+v err=%v", list, err)
	}
	m, err := env.svc.CoverHosts(ctx)
	if err != nil || len(m) != 2 || m["203.0.113.10"] != "cdn.example.org" || m["198.51.100.20"] != "edge.example.org" {
		t.Fatalf("CoverHosts: %v err=%v", m, err)
	}

	// 2. 同一地址再设 → 改写，不新增
	if _, err := env.svc.PutCoverHost(ctx, "203.0.113.10", "cdn2.example.org"); err != nil {
		t.Fatalf("改写: %v", err)
	}
	if m, _ := env.svc.CoverHosts(ctx); len(m) != 2 || m["203.0.113.10"] != "cdn2.example.org" {
		t.Fatalf("改写后: %v", m)
	}

	// 3. 校验：地址收 IPv4 与 IPv6 字面量（不收区域、非地址），域名要是点分小写域名
	for _, addr := range []string{"", "not-an-ip", "fe80::1%eth0", "203.0.113.256"} {
		_, err := env.svc.PutCoverHost(ctx, addr, "ok.example.org")
		wantErrCode(t, err, errs.ValidationFailed)
	}
	for _, host := range []string{"", "nodots", "a..b.com", "-a.example.org", "under_score.example.org", "示例.中国", "a b.example.org"} {
		_, err := env.svc.PutCoverHost(ctx, "192.0.2.77", host)
		wantErrCode(t, err, errs.ValidationFailed)
	}

	// 3b. 双栈：同一个伪装域名可再挂一个 IPv6（写法取规范小写，IPv4 映射写法按 IPv4 收）
	v6, err := env.svc.PutCoverHost(ctx, "2001:DB8:0:0::10", "cdn2.example.org")
	if err != nil || v6.Address != "2001:db8::10" {
		t.Fatalf("IPv6: %+v err=%v", v6, err)
	}
	if m, _ := env.svc.CoverHosts(ctx); len(m) != 3 || m["2001:db8::10"] != "cdn2.example.org" {
		t.Fatalf("双栈后: %v", m)
	}
	if mapped, err := env.svc.PutCoverHost(ctx, "::ffff:192.0.2.5", "mapped.example.org"); err != nil || mapped.Address != "192.0.2.5" {
		t.Fatalf("映射写法: %+v err=%v", mapped, err)
	}
	if err := env.svc.DeleteCoverHost(ctx, "192.0.2.5"); err != nil {
		t.Fatalf("清理映射行: %v", err)
	}

	// 4. 删除：删得掉，再删 404，地址写法不对 422
	if err := env.svc.DeleteCoverHost(ctx, "198.51.100.20"); err != nil {
		t.Fatalf("DeleteCoverHost: %v", err)
	}
	wantErrCode(t, env.svc.DeleteCoverHost(ctx, "198.51.100.20"), errs.NotFound)
	wantErrCode(t, env.svc.DeleteCoverHost(ctx, "bad"), errs.ValidationFailed)
	if m, _ := env.svc.CoverHosts(ctx); len(m) != 2 {
		t.Fatalf("删后: %v", m)
	}

	// 6. 伪装域名在同一地址族里不能给两个地址用（放最后：唯一约束冲突会让测试共用的事务作废）
	_, err = env.svc.PutCoverHost(ctx, "192.0.2.77", "cdn2.example.org")
	wantErrCode(t, err, errs.Conflict)
}

// 入口地址可以写域名（自家 DDNS）：规范成小写入库，列表与 CoverHosts 都带出来，删除同样按域名。
func TestCoverHostDomainAddressPG(t *testing.T) {
	env, ctx := newInvEnv(t)

	got, err := env.svc.PutCoverHost(ctx, " Entry.Example.Test ", "ddns.example.org")
	if err != nil || got.Address != "entry.example.test" || got.CoverHost != "ddns.example.org" {
		t.Fatalf("写域名地址: %+v err=%v", got, err)
	}
	m, err := env.svc.CoverHosts(ctx)
	if err != nil || m["entry.example.test"] != "ddns.example.org" {
		t.Fatalf("CoverHosts: %v err=%v", m, err)
	}
	if err := env.svc.DeleteCoverHost(ctx, "ENTRY.example.test"); err != nil {
		t.Fatalf("删域名地址: %v", err)
	}
	wantErrCode(t, env.svc.DeleteCoverHost(ctx, "entry.example.test"), errs.NotFound)
	// 残缺 IP 不能被当成域名写进库
	_, err = env.svc.PutCoverHost(ctx, "1.2.3", "x.example.org")
	wantErrCode(t, err, errs.ValidationFailed)
}

func TestCoverHostSecondV6Conflict(t *testing.T) {
	env, ctx := newInvEnv(t)
	if _, err := env.svc.PutCoverHost(ctx, "2001:db8::10", "cdn.example.org"); err != nil {
		t.Fatal(err)
	}
	_, err := env.svc.PutCoverHost(ctx, "2001:db8::11", "cdn.example.org")
	wantErrCode(t, err, errs.Conflict)
}
