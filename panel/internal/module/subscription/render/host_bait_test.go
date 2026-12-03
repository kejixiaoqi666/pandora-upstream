package render

import "testing"

// 命中的地址换成诱饵（端口 0 不换），没命中的不动；原切片不被改；全不命中时原样返回。
func TestWithHostBait(t *testing.T) {
	nodes := []Node{
		{Name: "台湾", Host: "TW.example.test", Port: 443},
		{Name: "日本", Host: "jp.example.test", Port: 443},
		{Name: "台湾中转", Host: "tw.example.test", Port: 8443},
	}
	bait := func(host string) (string, int, bool) {
		if host == "tw.example.test" {
			return "bait.example.test", 0, true
		}
		return "", 0, false
	}
	out := WithHostBait(nodes, bait)
	if out[0].Host != "bait.example.test" || out[0].Port != 443 || out[2].Host != "bait.example.test" || out[2].Port != 8443 {
		t.Fatalf("命中的应换诱饵且端口不变：%+v", out)
	}
	if out[1].Host != "jp.example.test" {
		t.Fatalf("没命中的不该换：%+v", out[1])
	}
	if nodes[0].Host != "TW.example.test" {
		t.Fatal("原切片不该被改")
	}
	withPort := WithHostBait(nodes, func(string) (string, int, bool) { return "198.51.100.7", 9443, true })
	if withPort[1].Host != "198.51.100.7" || withPort[1].Port != 9443 {
		t.Fatalf("配了端口应一并换：%+v", withPort[1])
	}
	none := WithHostBait(nodes, func(string) (string, int, bool) { return "", 0, false })
	if &none[0] != &nodes[0] {
		t.Fatal("全不命中应原样返回")
	}
	if got := WithHostBait(nodes, nil); &got[0] != &nodes[0] {
		t.Fatal("没有诱饵函数应原样返回")
	}
}
