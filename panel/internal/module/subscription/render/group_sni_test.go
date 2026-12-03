package render

import (
	"reflect"
	"testing"
)

func TestWithGroupSNI(t *testing.T) {
	reality := func(names ...any) Node {
		return Node{Name: "R", Type: "vless", Host: "r.example.test", Port: 443,
			Config: map[string]any{"security": "reality", "server_names": names}}
	}
	nodes := []Node{
		reality("a.example.test", "b.example.test", "g.example.test"),
		reality("solo.example.test"), // 只有一个：分不开，原样
		{Name: "TLS", Type: "vless", Host: "t.example.test", Port: 443,
			Config: map[string]any{"security": "tls", "server_names": []any{"a.example.test", "g.example.test"}}},
		{Name: "HY2", Type: "hysteria2", Host: "h.example.test", Port: 443, Config: map[string]any{}},
	}
	names := func(n Node) []any { return n.Config["server_names"].([]any) }

	in := WithGroupSNI(nodes, true)
	if got := names(in[0]); !reflect.DeepEqual(got, []any{"g.example.test"}) {
		t.Fatalf("内鬼组只拿最后一个：%v", got)
	}
	out := WithGroupSNI(nodes, false)
	if got := names(out[0]); !reflect.DeepEqual(got, []any{"a.example.test", "b.example.test"}) {
		t.Fatalf("组外去掉最后一个：%v", got)
	}
	for _, r := range [][]Node{in, out} {
		if len(names(r[1])) != 1 || len(names(r[2])) != 2 || !reflect.DeepEqual(r[3], nodes[3]) {
			t.Fatalf("单 SNI、非 Reality、非 vless 系线路不动：%+v", r)
		}
	}
	if len(names(nodes[0])) != 3 {
		t.Fatalf("输入线路被改了：%v", names(nodes[0]))
	}
	plain := []Node{nodes[1], nodes[3]}
	if got := WithGroupSNI(plain, true); &got[0] != &plain[0] {
		t.Fatal("没有可分的线路时原样返回，不复制")
	}
}
