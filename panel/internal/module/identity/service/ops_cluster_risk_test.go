package service

import (
	"testing"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
)

// 聚类风险：共用出口（注册数达到界线）不判人；机房出口至多判中；账号数多才判高。
func TestClusterRisk(t *testing.T) {
	shared := auditsvc.SharedEgressRegistrations
	cases := []struct {
		name       string
		accounts   int
		kind       string
		registered int
		want       string
	}{
		{"两个账号住宅", 2, "residential", 0, "low"},
		{"三个账号", 3, "residential", 3, "mid"},
		{"五个账号", 5, "residential", 5, "high"},
		{"机房出口两个账号只到中", 2, "datacenter", 0, "mid"},
		{"机房出口五个账号判高", 5, "datacenter", 5, "high"},
		{"共用出口前一档仍判人", 30, "datacenter", shared - 1, "high"},
		{"共用出口不判人", 30, "datacenter", shared, "low"},
		{"共用出口账号再多也不判", 500, "mobile", shared + 100, "low"},
	}
	for _, c := range cases {
		if got := clusterRisk(c.accounts, c.kind, c.registered); got != c.want {
			t.Errorf("%s: clusterRisk(%d,%q,%d)=%s 想要 %s", c.name, c.accounts, c.kind, c.registered, got, c.want)
		}
	}
	if isSharedEgress(shared-1) || !isSharedEgress(shared) {
		t.Fatal("共用出口界线应恰为 SharedEgressRegistrations")
	}
}
