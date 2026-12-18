package service

import (
	"context"
	"strings"
	"testing"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

func TestOriginHost(t *testing.T) {
	cases := []struct{ origin, referer, want string }{
		{"https://Shop.Example.com", "", "shop.example.com"},
		{"", "http://a.example.com:8080/x?y=1", "a.example.com"},
		{"null", "https://b.example.com/", "b.example.com"},
		{"chrome-extension://abc", "", ""},
		{"not a url", "", ""},
		{"", "", ""},
		{"https://[2001:db8::1]:443", "", "2001:db8::1"},
	}
	for _, c := range cases {
		if got := originHost(c.origin, c.referer); got != c.want {
			t.Errorf("originHost(%q,%q)=%q，期望 %q", c.origin, c.referer, got, c.want)
		}
	}
}

func TestResolveSource(t *testing.T) {
	s := &Service{}
	s.UseOrderSourceRules(fakeSourceRules{rules: settingssvc.OrderSource{ClientUARules: []settingssvc.ClientUARule{{Name: "示例客户端", Keyword: "democlient"}}}})
	ctx := context.Background()
	long := "https://" + strings.Repeat("a", 80) + ".example.com"
	cases := []struct {
		name         string
		d            draft
		kind, detail string
	}{
		{"人工单", draft{Manual: &manualDraft{}, Checkout: Checkout{Origin: RequestOrigin{UserAgent: "democlient/1"}}}, SourceAdmin, ""},
		{"客户端优先于来源页", draft{Checkout: Checkout{Origin: RequestOrigin{UserAgent: "DemoClient-Win/2", Origin: "https://x.example.com"}}}, SourceClient, "示例客户端"},
		{"网页", draft{Checkout: Checkout{Origin: RequestOrigin{UserAgent: "Mozilla", Referer: "https://x.example.com/p"}}}, SourceWeb, "x.example.com"},
		{"接口", draft{Checkout: Checkout{Origin: RequestOrigin{UserAgent: "curl/8"}}}, SourceAPI, ""},
		{"分销保留明细", draft{Reseller: true, Checkout: Checkout{Origin: RequestOrigin{Origin: "https://r.example.com"}}}, SourceReseller, "r.example.com"},
		{"明细截到 64 字", draft{Checkout: Checkout{Origin: RequestOrigin{Origin: long}}}, SourceWeb, strings.Repeat("a", 64)},
	}
	for _, c := range cases {
		kind, detail := s.resolveSource(ctx, c.d)
		if kind != c.kind || detail != c.detail {
			t.Errorf("%s: 得到 %q/%q，期望 %q/%q", c.name, kind, detail, c.kind, c.detail)
		}
	}
	// 没装规则：认不出客户端
	if kind, _ := (&Service{}).resolveSource(ctx, draft{Checkout: Checkout{Origin: RequestOrigin{UserAgent: "democlient/1"}}}); kind != SourceAPI {
		t.Errorf("没装规则时应算接口，实际 %q", kind)
	}
}
