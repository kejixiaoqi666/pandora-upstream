package protocols

import (
	"sort"
	"testing"
)

func TestDescriptorShape(t *testing.T) {
	all := All()
	if len(all) == 0 {
		t.Fatal("协议名单为空")
	}
	seen := map[string]bool{}
	for _, p := range all {
		if p.Name == "" || p.Status == "" || len(p.Networks) == 0 {
			t.Errorf("协议描述不完整: %+v", p)
		}
		if seen[p.Name] {
			t.Errorf("协议 %q 重复", p.Name)
		}
		seen[p.Name] = true
	}
	names := Names()
	if !sort.StringsAreSorted(names) || len(names) != len(all) {
		t.Fatalf("Names 应排序且与 All 等长: %v", names)
	}
	for name, schemes := range DNSProviders() {
		if len(schemes) == 0 {
			t.Errorf("托管商 %q 没有凭据方案", name)
		}
		for _, scheme := range schemes {
			if len(scheme) == 0 {
				t.Errorf("托管商 %q 有空的凭据方案", name)
			}
		}
	}
}

// 预留协议不进 All / Names（节点端能力矩阵与面板可下发名单），只进 ReservedNames。
func TestAllReturnsCopies(t *testing.T) {
	first := All()
	first[0].Networks[0] = "changed"
	if All()[0].Networks[0] == "changed" {
		t.Fatal("All 返回了内部切片")
	}
	providers := DNSProviders()
	delete(providers, "cloudflare")
	if _, ok := DNSProviders()["cloudflare"]; !ok {
		t.Fatal("DNSProviders 返回了内部 map")
	}
}
