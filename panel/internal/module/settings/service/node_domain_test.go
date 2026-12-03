package service

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

func TestNodeURLFallsBackAndTakesEffectImmediately(t *testing.T) {
	ctx := context.Background()
	al := &auditLog{}
	s := newService(&kvStore{kv: map[string]json.RawMessage{}}, fakeTx{}, nil, nil, al)
	s.UseSiteURLConfig("https://panel.example.test", false)

	if got := s.NodeURL(ctx); got != "https://panel.example.test" {
		t.Fatalf("没设时应回落配置值，得到 %q", got)
	}
	if s.NodeURLStored(ctx) != "" {
		t.Fatal("没设时存的值应为空")
	}

	if err := s.SetNodeURL(ctx, " HTTPS://Node.Example.TEST/ "); err != nil {
		t.Fatalf("SetNodeURL: %v", err)
	}
	if got := s.NodeURL(ctx); got != "https://node.example.test" {
		t.Fatalf("保存后应立即读到新值，得到 %q", got)
	}
	if len(al.entries) != 1 || al.entries[0].action != auditNodeURLChanged {
		t.Fatalf("应写一条审计：%+v", al.entries)
	}

	// 没变化不再写审计
	if err := s.SetNodeURL(ctx, "https://node.example.test"); err != nil {
		t.Fatal(err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("没变化不该再写审计：%d", len(al.entries))
	}

	// 清空回落配置值
	if err := s.SetNodeURL(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if got := s.NodeURL(ctx); got != "https://panel.example.test" {
		t.Fatalf("清空后应回落配置值，得到 %q", got)
	}
}

func TestSetNodeURLRejectsBadValues(t *testing.T) {
	ctx := context.Background()
	s := newService(&kvStore{kv: map[string]json.RawMessage{}}, fakeTx{}, nil, nil, &auditLog{})
	s.UseSiteURLConfig("https://panel.example.test", false)
	assertNodeURLField(t, s.SetNodeURL(ctx, "http://node.example.test"), siteURLMsgHTTPS)
	assertNodeURLField(t, s.SetNodeURL(ctx, "https://node.example.test/path"), siteURLMsgFormat)
	assertNodeURLField(t, s.SetNodeURL(ctx, "node.example.test"), siteURLMsgFormat)
}

// 请求字段叫 node_url，错误也标在 node_url 上（原来标在 url 上，前端对不上输入框）。
func assertNodeURLField(t *testing.T, err error, want string) {
	t.Helper()
	e := errs.As(err)
	if e == nil || e.Code != errs.ValidationFailed || e.Fields["node_url"] != want || e.Fields["url"] != "" {
		t.Fatalf("want node_url field %q, got %v", want, err)
	}
}

// 两项一起改：一项不合规两项都不写、不审计；两项都错时字段错误一起回；都合规时两项都写。
func TestSetDomainsAllOrNothing(t *testing.T) {
	ctx := context.Background()
	al := &auditLog{}
	s := newService(&kvStore{kv: map[string]json.RawMessage{}}, fakeTx{}, nil, nil, al)
	s.UseSiteURLConfig("https://panel.example.test", false)
	good, bad := "https://node.example.test", []string{"grpc", "grpc", "https"}

	err := s.SetDomains(ctx, &good, &bad)
	if e := errs.As(err); e == nil || e.Fields["transport_order"] == "" || e.Fields["node_url"] != "" {
		t.Fatalf("只有优先序不合规时应只标 transport_order，得到 %v", err)
	}
	if s.NodeURLStored(ctx) != "" || len(al.entries) != 0 {
		t.Fatalf("有一项不合规时另一项不该写：stored=%q audit=%d", s.NodeURLStored(ctx), len(al.entries))
	}

	badURL := "http://node.example.test"
	if e := errs.As(s.SetDomains(ctx, &badURL, &bad)); e == nil || e.Fields["node_url"] == "" || e.Fields["transport_order"] == "" {
		t.Fatalf("两项都错时应一起回，得到 %v", e)
	}

	order := []string{"https", "grpc", "websocket"}
	if err := s.SetDomains(ctx, &good, &order); err != nil {
		t.Fatal(err)
	}
	got, _ := s.NodeTransportOrder(ctx)
	if s.NodeURLStored(ctx) != good || len(got) != 3 || got[0] != "https" || len(al.entries) != 2 {
		t.Fatalf("两项都该写：stored=%q order=%v audit=%d", s.NodeURLStored(ctx), got, len(al.entries))
	}
}
