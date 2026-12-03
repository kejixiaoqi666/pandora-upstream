package render

import (
	"reflect"
	"testing"
)

func TestMarkSNI(t *testing.T) {
	cases := map[string]string{
		"edge.example.test": "edge-abcd2345.example.test",
		"a.b.example.test":  "a-abcd2345.b.example.test",
		"localhost":         "localhost-abcd2345",
	}
	for in, want := range cases {
		if got := MarkSNI(in, "abcd2345"); got != want {
			t.Fatalf("MarkSNI(%q) = %q，应为 %q", in, got, want)
		}
	}
}

func TestSNIMarkFromDigest(t *testing.T) {
	m := SNIMarkFromDigest([]byte{1, 2, 3, 4, 5, 6})
	if len(m) != SNIMarkLen {
		t.Fatalf("长度：%q", m)
	}
	if got := ExtractSNIMarks(MarkSNI("edge.example.test", m)); len(got) != 1 || got[0] != m {
		t.Fatalf("拼进去的短码应能提出来：%v vs %q", got, m)
	}
	if SNIMarkFromDigest([]byte{1, 2}) != "" {
		t.Fatal("摘要不足 5 字节应返回空")
	}
}

func TestWithSNIMarkOnlyUnverifiedHy2Tuic(t *testing.T) {
	nodes := []Node{
		{Name: "hy2-insecure", Type: "hysteria2", Config: map[string]any{"server_name": "edge.example.test", "allow_insecure": true}},
		{Name: "tuic-pin", Type: "tuic", Config: map[string]any{"server_name": "t.example.test", "cert_mode": "self", "cert_fingerprint": "ab"}},
		{Name: "hy2-verified", Type: "hysteria2", Config: map[string]any{"server_name": "real.example.test"}},
		{Name: "hy2-no-sni", Type: "hysteria2", Config: map[string]any{"allow_insecure": true}},
		{Name: "vless-insecure", Type: "vless", Config: map[string]any{"server_name": "v.example.test", "allow_insecure": true}},
	}
	before := make([]map[string]any, len(nodes))
	for i, n := range nodes {
		before[i] = map[string]any{}
		for k, v := range n.Config {
			before[i][k] = v
		}
	}
	out := WithSNIMark(nodes, "abcd2345")
	want := []string{"edge-abcd2345.example.test", "t-abcd2345.example.test", "real.example.test", "", "v.example.test"}
	for i, n := range out {
		if got := cfgStr(n.Config, "server_name", ""); got != want[i] {
			t.Fatalf("%s：SNI = %q，应为 %q", n.Name, got, want[i])
		}
	}
	// 入参（可能是共享缓存）一个字不改
	for i, n := range nodes {
		if !reflect.DeepEqual(n.Config, before[i]) {
			t.Fatalf("%s 的入参 Config 被改了：%v", n.Name, n.Config)
		}
	}
	// 没有可改的线路时原样返回
	plain := nodes[2:3]
	if got := WithSNIMark(plain, "abcd2345"); &got[0] != &plain[0] {
		t.Fatal("没有可改的线路应返回原切片")
	}
	if got := WithSNIMark(nodes, ""); &got[0] != &nodes[0] {
		t.Fatal("空短码应返回原切片")
	}
}

func TestExtractSNIMarks(t *testing.T) {
	log := "sni=EDGE-ABCD2345.example.test ip=x\nsni=edge-abcd2345.example.test\nsni=t-zzzz7777.example.test\nsni=plain.example.test"
	if got := ExtractSNIMarks(log); !reflect.DeepEqual(got, []string{"abcd2345", "zzzz7777"}) {
		t.Fatalf("提取：%v", got)
	}
}
