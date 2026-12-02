package service

import (
	"context"
	"encoding/json"
	"testing"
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
	assertURLField(t, s.SetNodeURL(ctx, "http://node.example.test"), siteURLMsgHTTPS)
	assertURLField(t, s.SetNodeURL(ctx, "https://node.example.test/path"), siteURLMsgFormat)
	assertURLField(t, s.SetNodeURL(ctx, "node.example.test"), siteURLMsgFormat)
}
