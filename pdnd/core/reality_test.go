package core

import "testing"

func TestInboundRealityTarget(t *testing.T) {
	cases := []struct {
		name   string
		raw    map[string]any
		dest   string
		sni    string
		wantOK bool
	}{
		{"列表取第一项", map[string]any{"security": "reality", "dest": "www.example.com:443", "server_names": []any{"", " A.Example.com. ", "b.example.com"}}, "www.example.com:443", "a.example.com", true},
		{"字符串列表", map[string]any{"security": "REALITY", "dest": " t.example:8443 ", "server_names": []string{"x.example"}}, "t.example:8443", "x.example", true},
		{"单个字符串", map[string]any{"security": "reality", "dest": "t.example:443", "server_names": "y.example"}, "t.example:443", "y.example", true},
		{"没有 server_names 用 dest 主机", map[string]any{"security": "reality", "dest": "t.example:443"}, "t.example:443", "t.example", true},
		{"IPv6 dest", map[string]any{"security": "reality", "dest": "[2001:db8::1]:443"}, "[2001:db8::1]:443", "2001:db8::1", true},
		{"不是 reality", map[string]any{"security": "none", "dest": "t.example:443"}, "", "", false},
		{"没有 security", map[string]any{"dest": "t.example:443"}, "", "", false},
		{"dest 为空", map[string]any{"security": "reality"}, "", "", false},
		{"dest 不带端口", map[string]any{"security": "reality", "dest": "t.example"}, "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dest, sni, ok := InboundRealityTarget(tc.raw)
			if ok != tc.wantOK || dest != tc.dest || sni != tc.sni {
				t.Fatalf("got (%q, %q, %v), want (%q, %q, %v)", dest, sni, ok, tc.dest, tc.sni, tc.wantOK)
			}
		})
	}
}
