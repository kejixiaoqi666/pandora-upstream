package service

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

func TestOrderSourceDefaultsEmpty(t *testing.T) {
	s := newPurchaseService(&kvStore{kv: map[string]json.RawMessage{}}, &auditLog{})
	v, err := s.OrderSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if v.ClientUARules == nil || len(v.ClientUARules) != 0 {
		t.Fatalf("缺省应为空表（非 nil）：%#v", v.ClientUARules)
	}
}

func TestSetOrderSourceNormalizesPersistsAndAuditsOnce(t *testing.T) {
	ctx := context.Background()
	al := &auditLog{}
	s := newPurchaseService(&kvStore{kv: map[string]json.RawMessage{}}, al)

	in := OrderSource{ClientUARules: []ClientUARule{{Name: " 七七 Windows ", Keyword: " QiqiWin/ "}, {Name: "安卓", Keyword: "QiqiAndroid"}}}
	if err := s.SetOrderSource(ctx, in); err != nil {
		t.Fatal(err)
	}
	got, err := s.OrderSource(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.ClientUARules) != 2 || got.ClientUARules[0] != (ClientUARule{Name: "七七 Windows", Keyword: "QiqiWin/"}) {
		t.Fatalf("读回：%#v", got.ClientUARules)
	}
	if len(al.entries) != 1 || al.entries[0].action != auditOrderSourceChanged || al.entries[0].data["group"] != "order_source" {
		t.Fatalf("审计：%#v", al.entries)
	}
	// 同样的值再存一次：不写、不审计
	if err := s.SetOrderSource(ctx, in); err != nil {
		t.Fatal(err)
	}
	if len(al.entries) != 1 {
		t.Fatalf("没变也写了审计：%d", len(al.entries))
	}
	// 清空：从有到无算改动
	if err := s.SetOrderSource(ctx, OrderSource{ClientUARules: []ClientUARule{}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.OrderSource(ctx); len(got.ClientUARules) != 0 || len(al.entries) != 2 {
		t.Fatalf("清空后 %#v 审计 %d", got.ClientUARules, len(al.entries))
	}
}

func TestSetOrderSourceValidation(t *testing.T) {
	ctx := context.Background()
	s := newPurchaseService(&kvStore{kv: map[string]json.RawMessage{}}, &auditLog{})

	cases := []struct {
		rules []ClientUARule
		field string
	}{
		{[]ClientUARule{{Name: "", Keyword: "abc"}}, "client_ua_rules.0.name"},
		{[]ClientUARule{{Name: strings.Repeat("名", 33), Keyword: "abc"}}, "client_ua_rules.0.name"},
		{[]ClientUARule{{Name: "a\tb", Keyword: "abc"}}, "client_ua_rules.0.name"},
		{[]ClientUARule{{Name: "x", Keyword: "a"}}, "client_ua_rules.0.keyword"},
		{[]ClientUARule{{Name: "x", Keyword: strings.Repeat("k", 65)}}, "client_ua_rules.0.keyword"},
		{[]ClientUARule{{Name: "x", Keyword: "ab\ncd"}}, "client_ua_rules.0.keyword"},
		{[]ClientUARule{{Name: "x", Keyword: "Clash"}, {Name: "y", Keyword: "clash"}}, "client_ua_rules.1.keyword"},
	}
	for i, c := range cases {
		err := s.SetOrderSource(ctx, OrderSource{ClientUARules: c.rules})
		if err == nil {
			t.Fatalf("#%d 应拒绝", i)
		}
		assertFieldValidation(t, err, c.field)
	}
	many := make([]ClientUARule, ClientUARuleMax+1)
	for i := range many {
		many[i] = ClientUARule{Name: "n", Keyword: "kw" + strconv.Itoa(i)}
	}
	assertFieldValidation(t, s.SetOrderSource(ctx, OrderSource{ClientUARules: many}), "client_ua_rules")
}

func TestOrderSourceInvalidStoredFallsBackEmpty(t *testing.T) {
	st := &kvStore{kv: map[string]json.RawMessage{
		keyOrderSourceClientUARules: json.RawMessage(`[{"name":"","keyword":"x"}]`),
	}}
	s := newPurchaseService(st, &auditLog{})
	v, err := s.OrderSource(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(v.ClientUARules) != 0 {
		t.Fatalf("库里值非法应按空表：%#v", v.ClientUARules)
	}
}

func TestMatchClientUA(t *testing.T) {
	v := OrderSource{ClientUARules: []ClientUARule{
		{Name: "Windows 客户端", Keyword: "QiqiWin"},
		{Name: "安卓客户端", Keyword: "okhttp"},
	}}
	cases := map[string]string{
		"":                                   "",
		"Mozilla/5.0 (Windows NT 10.0)":      "",
		"qiqiwin/2.3.1 (Windows)":            "Windows 客户端",
		"QiqiWin/2.3.1 okhttp/4.12":          "Windows 客户端", // 先后：第一条命中为准
		"Dalvik/2.1.0 okhttp/4.12.0 Android": "安卓客户端",
	}
	for ua, want := range cases {
		if got := v.MatchClientUA(ua); got != want {
			t.Fatalf("UA %q：得到 %q，要 %q", ua, got, want)
		}
	}
	if (OrderSource{}).MatchClientUA("anything") != "" {
		t.Fatal("空表不应命中")
	}
}
