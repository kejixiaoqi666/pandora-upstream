package counter

import (
	"sort"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// 计数按 (用户 ID, 入口链式成员) 分开：同一编号在不同组（删组重建）也分开，Drain 带出组与编号；
// Remove 删掉这个用户全部成员下的计数器。
func TestRegistrySplitsByChainMember(t *testing.T) {
	r := NewRegistry()
	r.Get(core.User{ID: 7}).AddUp(10)
	r.Get(core.User{ID: 7, ChainGroup: "g1", ChainCode: 2}).AddDown(30)
	r.Get(core.User{ID: 7, ChainGroup: "g1", ChainCode: 2}).AddUp(1)
	r.Get(core.User{ID: 7, ChainGroup: "g2", ChainCode: 2}).AddUp(5)
	r.Get(core.User{ID: 8}).AddUp(4)

	got := r.Drain()
	sort.Slice(got, func(i, j int) bool {
		if got[i].ID != got[j].ID {
			return got[i].ID < got[j].ID
		}
		return got[i].ChainGroup < got[j].ChainGroup
	})
	want := []core.UserTraffic{
		{ID: 7, Upload: 10},
		{ID: 7, ChainGroup: "g1", ChainCode: 2, Upload: 1, Download: 30},
		{ID: 7, ChainGroup: "g2", ChainCode: 2, Upload: 5},
		{ID: 8, Upload: 4},
	}
	if len(got) != len(want) {
		t.Fatalf("Drain = %+v，应为 %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Drain = %+v，应为 %+v", got, want)
		}
	}

	r.Remove(7)
	r.Get(core.User{ID: 8}).AddUp(1)
	r.mu.RLock()
	n := len(r.byUser)
	r.mu.RUnlock()
	if n != 1 {
		t.Fatalf("Remove(7) 后应只剩用户 8 的计数器，还有 %d 个", n)
	}
}
