package service

import (
	"context"
	"encoding/json"
	"testing"
)

func TestSetSubscriptionExtrasImportShortlink(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{}}
	al := &auditLog{}
	s := newSubscriptionExtrasService(st, al)
	ctx := context.Background()

	e, err := s.SubscriptionExtras(ctx)
	if err != nil || e.ImportShortlinkURL != "" {
		t.Fatalf("缺省应为空：%q %v", e.ImportShortlinkURL, err)
	}
	v := "  https://short.example.com/  "
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{ImportShortlinkURL: &v}); err != nil {
		t.Fatalf("set: %v", err)
	}
	if e, _ = s.SubscriptionExtras(ctx); e.ImportShortlinkURL != "https://short.example.com/" {
		t.Fatalf("读回 %q", e.ImportShortlinkURL)
	}
	if len(al.entries) != 1 {
		t.Fatalf("audit count %d", len(al.entries))
	}
	// 只改别的项时保持原值
	info := true
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{InfoNodes: &info}); err != nil {
		t.Fatalf("set info: %v", err)
	}
	if e, _ = s.SubscriptionExtras(ctx); e.ImportShortlinkURL != "https://short.example.com/" {
		t.Fatalf("被覆盖 %q", e.ImportShortlinkURL)
	}
	empty := ""
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{ImportShortlinkURL: &empty}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if e, _ = s.SubscriptionExtras(ctx); e.ImportShortlinkURL != "" {
		t.Fatalf("清空后 %q", e.ImportShortlinkURL)
	}
}

func TestNormalizeImportShortlinkRejects(t *testing.T) {
	ctx := context.Background()
	s := newSubscriptionExtrasService(&kvStore{kv: map[string]json.RawMessage{}}, &auditLog{})
	for _, v := range []string{
		"http://short.example.com",
		"short.example.com",
		"javascript:alert(1)",
		"https://",
		"https://u:p@short.example.com",
		"https://short.example.com/?url=x",
		"https://short.example.com/#x",
		"https://short.example.com/a b",
		`https://short.example.com/"x`,
		"https://short.example.com/" + string(make([]byte, 200)),
	} {
		v := v
		err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{ImportShortlinkURL: &v})
		assertFieldValidation(t, err, "import_shortlink_url")
	}
	ok := "https://short.example.com/new"
	if err := s.SetSubscriptionExtras(ctx, SubscriptionExtrasUpdate{ImportShortlinkURL: &ok}); err != nil {
		t.Fatalf("合法地址被拒：%v", err)
	}
}
