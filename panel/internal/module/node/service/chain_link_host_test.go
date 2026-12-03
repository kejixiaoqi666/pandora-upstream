package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/module/node/model"
)

// 链路地址优先动态域名（家宽 IP 会变，记录里的 IP 可能过期），其次 IPv4、IPv6。
func TestChainLinkHostPrefersDDNS(t *testing.T) {
	s := func(v string) *string { return &v }
	cases := []struct {
		name string
		srv  model.Server
		want string
	}{
		{"域名优先", model.Server{PublicIPv4: s("203.0.113.9"), DDNSHost: s("home.example.test")}, "home.example.test"},
		{"只有 IPv4", model.Server{PublicIPv4: s("203.0.113.9")}, "203.0.113.9"},
		{"域名为空串退回 IPv4", model.Server{PublicIPv4: s("203.0.113.9"), DDNSHost: s("")}, "203.0.113.9"},
		{"只有 IPv6", model.Server{PublicIPv6: s("2001:db8::1")}, "2001:db8::1"},
		{"都没有", model.Server{}, ""},
	}
	for _, c := range cases {
		if got := chainLinkHost(c.srv); got != c.want {
			t.Fatalf("%s: 得到 %q，应为 %q", c.name, got, c.want)
		}
	}
}
