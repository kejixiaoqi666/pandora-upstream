package counter

import (
	"sort"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// 计数按 (用户 ID, 入口链式成员编号) 分开，Drain 带出编号；Remove 删掉这个用户全部编号下的计数器。
func TestRegistrySplitsByChainCode(t *testing.T) {
	r := NewRegistry()
	r.Get(7, 0).AddUp(10)
	r.Get(7, 2).AddDown(30)
	r.Get(7, 2).AddUp(1)
	r.Get(8, 0).AddUp(4)

	got := r.Drain()
	sort.Slice(got, func(i, j int) bool {
		if got[i].ID != got[j].ID {
			return got[i].ID < got[j].ID
		}
		return got[i].ChainCode < got[j].ChainCode
	})
	want := []core.UserTraffic{{ID: 7, Upload: 10}, {ID: 7, ChainCode: 2, Upload: 1, Download: 30}, {ID: 8, Upload: 4}}
	if len(got) != len(want) {
		t.Fatalf("Drain = %+v，应为 %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Drain = %+v，应为 %+v", got, want)
		}
	}

	r.Remove(7)
	r.Get(8, 0).AddUp(1)
	r.mu.RLock()
	n := len(r.byUser)
	r.mu.RUnlock()
	if n != 1 {
		t.Fatalf("Remove(7) 后应只剩用户 8 的计数器，还有 %d 个", n)
	}
}
