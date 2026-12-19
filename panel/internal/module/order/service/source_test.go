package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aegispanel/aegis/internal/module/order/model"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

type fakeSourceRules struct {
	rules []settingssvc.ClientUARule
	err   error
	calls int
}

func (f *fakeSourceRules) OrderSource(context.Context) (settingssvc.OrderSource, error) {
	f.calls++
	return settingssvc.OrderSource{ClientUARules: f.rules}, f.err
}

func TestOriginHost(t *testing.T) {
	cases := []struct{ origin, referer, want string }{
		{"https://Shop.Example.com", "", "shop.example.com"},
		{"", "http://a.example.com:8080/x?y=1", "a.example.com"},
		// 浏览器在隐私场景下发 Origin: null，这时看 Referer
		{"null", "https://b.example.com/", "b.example.com"},
		{"chrome-extension://abc", "https://c.example.com/p", "c.example.com"},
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
	rules := &fakeSourceRules{rules: []settingssvc.ClientUARule{{Name: "示例客户端", Keyword: "democlient"}, {Name: "安卓", Keyword: "okhttp"}}}
	s := &Service{}
	s.UseOrderSourceRules(rules)
	ctx := context.Background()
	o := func(ua, origin, referer string) Checkout {
		return Checkout{Origin: RequestOrigin{UserAgent: ua, Origin: origin, Referer: referer}}
	}
	long := "https://" + strings.Repeat("a", 80) + ".example.com"
	orig := &model.Order{Source: SourceClient, SourceDetail: "旧客户端"}
	cases := []struct {
		name         string
		d            draft
		kind, detail string
	}{
		{"人工单不看请求头", draft{Manual: &manualDraft{}, Checkout: o("democlient/1", "https://x.example.com", "")}, SourceAdmin, ""},
		{"迟到款重买照抄原单", draft{SourceOf: orig, Checkout: o("curl/8", "", "")}, SourceClient, "旧客户端"},
		{"客户端优先于来源页", draft{Checkout: o("DemoClient-Win/2 okhttp/4", "https://x.example.com", "")}, SourceClient, "示例客户端"},
		{"网页", draft{Checkout: o("Mozilla/5.0", "", "https://x.example.com/p")}, SourceWeb, "x.example.com"},
		{"接口", draft{Checkout: o("curl/8", "", "")}, SourceAPI, ""},
		{"分销保留明细", draft{Reseller: true, Checkout: o("", "https://r.example.com", "")}, SourceReseller, "r.example.com"},
		{"分销没有线索", draft{Reseller: true}, SourceReseller, ""},
		{"明细截到 64 字", draft{Checkout: o("", long, "")}, SourceWeb, strings.Repeat("a", 64)},
	}
	for _, c := range cases {
		kind, detail := s.resolveSource(ctx, c.d)
		if kind != c.kind || detail != c.detail {
			t.Errorf("%s：得到 %q/%q，期望 %q/%q", c.name, kind, detail, c.kind, c.detail)
		}
	}

	// 没带 UA 不读规则；读规则失败按没有规则，带来源页的仍记网页
	rules.calls = 0
	if kind, _ := s.resolveSource(ctx, draft{Checkout: o("", "https://x.example.com", "")}); kind != SourceWeb || rules.calls != 0 {
		t.Errorf("没带 UA：%q，读了 %d 次规则", kind, rules.calls)
	}
	rules.err = errors.New("boom")
	if kind, detail := s.resolveSource(ctx, draft{Checkout: o("democlient/1", "https://a.example.com", "")}); kind != SourceWeb || detail != "a.example.com" {
		t.Errorf("读规则失败应按网页记，得到 %q/%q", kind, detail)
	}
	// 没装规则：认不出客户端
	if kind, _ := (&Service{}).resolveSource(ctx, draft{Checkout: o("democlient/1", "", "")}); kind != SourceAPI {
		t.Errorf("没装规则时应算接口，得到 %q", kind)
	}
}
