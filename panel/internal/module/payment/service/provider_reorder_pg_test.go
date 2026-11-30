package service

import (
	"testing"
)

// 排序：按给定顺序重排，列表与用户端方式都跟着变；缺少或多出渠道回 422。
func TestReorderProviders(t *testing.T) {
	e, ctx := newEnv(t)
	for _, code := range []string{"zz-a", "zz-b"} {
		if _, err := e.svc.CreateProvider(ctx, CreateProviderInput{
			Code: code, Adapter: AdapterCoinbase,
			ProviderSettings: ProviderSettings{DisplayName: code, Key: "k", WebhookSecret: "w"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	views, err := e.svc.ListProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	codes := make([]string, 0, len(views))
	for _, v := range views {
		codes = append(codes, v.Code)
	}
	// 把最后一个挪到最前
	next := append([]string{codes[len(codes)-1]}, codes[:len(codes)-1]...)
	if err := e.svc.ReorderProviders(ctx, next); err != nil {
		t.Fatal(err)
	}
	after, err := e.svc.ListProviders(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after[0].Code != next[0] {
		t.Fatalf("排序没生效: %v", after)
	}
	if err := e.svc.ReorderProviders(ctx, next[1:]); err == nil {
		t.Fatal("缺渠道应报错")
	}
	if err := e.svc.ReorderProviders(ctx, append(next[:len(next):len(next)], "nope")); err == nil {
		t.Fatal("多出渠道应报错")
	}
}
