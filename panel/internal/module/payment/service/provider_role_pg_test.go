package service

import (
	"context"
	"errors"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
)

func newRoleProvider(t *testing.T, ctx context.Context, e *env, method string) ProviderWriteResult {
	t.Helper()
	in := epaySettings("1001", "test-key", "https://pay.example.test")
	in.Methods = []string{method}
	p, err := e.svc.CreateProvider(ctx, CreateProviderInput{
		Code: "role-" + uuid.New().String()[:8], Adapter: AdapterEpay, ProviderSettings: in,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestProviderRoutingRolePG(t *testing.T) {
	e, ctx := newEnv(t)
	a := newRoleProvider(t, ctx, e, "alipay")
	b := newRoleProvider(t, ctx, e, "wechat")
	c := newRoleProvider(t, ctx, e, "qqpay")
	set := e.svc.SetProviderRoutingRole
	for _, role := range []string{"", "paused", "primary", "backup"} {
		if err := set(ctx, c.Code, role); err == nil || errs.As(err).Fields["routing_role"] == "" {
			t.Fatalf("不应允许 qqpay 设为 %q: %v", role, err)
		}
	}
	for _, role := range []string{"backup", "primary", "primary"} {
		if err := set(ctx, a.Code, role); err != nil {
			t.Fatal(err)
		}
	}
	in := epaySettings("1001", "", "https://pay.example.test")
	in.Methods = []string{"qqpay"}
	if _, err := e.svc.UpdateProvider(ctx, a.Code, in); err == nil || errs.As(err).Fields["methods"] == "" {
		t.Fatalf("主收不应能移除最后一种支持的方式: %v", err)
	}
	if err := set(ctx, b.Code, "primary"); err != nil {
		t.Fatal(err)
	}
	views, err := e.svc.ListProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for code, role := range map[string]string{a.Code: "normal", b.Code: "primary", c.Code: "normal"} {
		p := findProvider(t, views, code)
		if p.RoutingRole != role || !p.Enabled || p.AcceptingNew {
			t.Fatalf("%s 角色=%s 启用=%t 收新单=%t", code, p.RoutingRole, p.Enabled, p.AcceptingNew)
		}
	}
	if e.count(t, ctx, `SELECT count(*) FROM audit_events WHERE action = 'payment_provider.routing_role'
		AND resource_id = ? AND data->'before'->>'routing_role' = 'primary' AND data->'after'->>'routing_role' = 'normal'`, a.ID) != 1 {
		t.Fatal("原主收自动降级未审计")
	}
}

func TestProviderRoutingRoleConcurrentPG(t *testing.T) {
	e, ctx := newCommitEnv(t)
	a := newRoleProvider(t, ctx, e, "wxpay")
	b := newRoleProvider(t, ctx, e, "alipay")
	start := make(chan struct{})
	done := make(chan error, 2)
	for _, p := range []ProviderWriteResult{a, b} {
		go func() {
			<-start
			done <- e.svc.SetProviderRoutingRole(ctx, p.Code, "primary")
		}()
	}
	close(start)
	if err := errors.Join(<-done, <-done); err != nil {
		t.Fatal(err)
	}
	if e.count(t, ctx, `SELECT count(*) FROM payment_providers WHERE id IN (?, ?) AND routing_role = 'primary'`, a.ID, b.ID) != 1 {
		t.Fatal("并发设主收后应恰有一个主收")
	}
	if err := e.exec(ctx, `UPDATE payment_providers SET routing_role = 'primary' WHERE id IN (?, ?)`, a.ID, b.ID); err == nil {
		t.Fatal("唯一索引没有拦住两个主收")
	}
	if err := e.exec(ctx, `UPDATE payment_providers SET routing_role = 'paused' WHERE id = ?`, a.ID); err == nil {
		t.Fatal("暂停不是合法角色")
	}
}
