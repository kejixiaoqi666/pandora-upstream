package render

import (
	"reflect"
	"testing"
)

func TestMarkShortID(t *testing.T) {
	for _, c := range []struct {
		sid, want string
		ok        bool
	}{
		{"ab12cd34", "ab12cd3400c0ffee", true},
		{"AB12", "ab12000000c0ffee", true},
		{"", "0000000000c0ffee", true},
		{"ab12cd3456", "", false}, // 超过 4 字节，没有位置放码
		{"abc", "", false},        // 奇数位
		{"zz12", "", false},       // 不是十六进制
	} {
		got, ok := MarkShortID(c.sid, "00c0ffee")
		if got != c.want || ok != c.ok {
			t.Errorf("MarkShortID(%q) = %q,%v，想要 %q,%v", c.sid, got, ok, c.want, c.ok)
		}
	}
}

func TestSIDMarkFromDigest(t *testing.T) {
	if got := SIDMarkFromDigest([]byte{0xde, 0xad, 0xbe, 0xef, 0x01}); got != "deadbeef" {
		t.Fatal(got)
	}
	if got := SIDMarkFromDigest([]byte{0, 0, 0, 0}); got != "00000001" {
		t.Fatalf("全零的码要避开：%s", got)
	}
	if got := SIDMarkFromDigest([]byte{1, 2}); got != "" {
		t.Fatal(got)
	}
}

func TestWithSIDMark(t *testing.T) {
	reality := func(typ string, markable bool, sids ...any) Node {
		return Node{Type: typ, RealitySIDMark: markable, Config: map[string]any{"security": "reality", "short_ids": sids}}
	}
	nodes := []Node{
		reality("vless", true, "ab12cd34", "0123456789abcdef"),
		reality("vless", false, "ab12cd34"),
		reality("trojan", true, "0123456789abcdef"),
		{Type: "vless", RealitySIDMark: true, Config: map[string]any{"tls": true, "short_ids": []any{"ab12"}}},
		reality("hysteria2", true, "ab12"),
	}
	out := WithSIDMark(nodes, "00c0ffee")
	if got := out[0].Config["short_ids"]; !reflect.DeepEqual(got, []any{"ab12cd3400c0ffee", "0123456789abcdef"}) {
		t.Fatalf("个数顺序不变、能拼的拼、长的原样：%v", got)
	}
	if !reflect.DeepEqual(nodes[0].Config["short_ids"], []any{"ab12cd34", "0123456789abcdef"}) {
		t.Fatal("共享线路被改了")
	}
	for i := 1; i < len(out); i++ {
		if !reflect.DeepEqual(out[i].Config, nodes[i].Config) {
			t.Fatalf("第 %d 条不该改：%v", i, out[i].Config)
		}
	}
	if got := WithSIDMark(nodes[1:], "00c0ffee"); &got[0] != &nodes[1] {
		t.Fatal("没有可改的线路应原样返回")
	}
	if got := WithSIDMark(nodes, ""); &got[0] != &nodes[0] {
		t.Fatal("空码应原样返回")
	}
}

func TestExtractSIDMarks(t *testing.T) {
	text := `msg="Reality 专属 short_id" short_id=ab12cd3400c0ffee
vless://u@h:443?sid=AB12CD3400C0FFEE&pbk=x
short-id: "0000000012345678"
short_id=ab12cd3400000000
sid=ab12cd34`
	if got := ExtractSIDMarks(text); !reflect.DeepEqual(got, []string{"00c0ffee", "12345678"}) {
		t.Fatalf("%v", got)
	}
}
