package core

import (
	"net/netip"
	"testing"
)

// 读本地路由表（不用 root）：每台 Linux 的 table local 都有 `local 127.0.0.0/8 dev lo` 与 lo 的主机路由，
// 同表的 `broadcast 127.255.255.255` 不是 RTN_LOCAL，不能算进来。
func TestLocalRoutePrefixesReadsLocalTable(t *testing.T) {
	routes, err := localRoutePrefixes()
	if err != nil {
		t.Fatal(err)
	}
	has := func(p string) bool {
		for _, r := range routes {
			if r == netip.MustParsePrefix(p) {
				return true
			}
		}
		return false
	}
	for _, want := range []string{"127.0.0.0/8", "127.0.0.1/32"} {
		if !has(want) {
			t.Errorf("缺 %s：%v", want, routes)
		}
	}
	if has("127.255.255.255/32") {
		t.Errorf("广播路由不该算本机：%v", routes)
	}
}
