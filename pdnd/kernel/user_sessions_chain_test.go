package kernel

import (
	"sort"
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// 入口链式：同一个人走成员别名凭据的流量按成员编号分开记（面板按成员倍率计费），本人的仍记在编号 0；
// 撤销按用户 ID，别名的连接一起断。
func TestUserSessionsSplitTrafficByChainCode(t *testing.T) {
	var s userSessions
	base := core.User{ID: 7, UUID: "base"}
	alias := core.User{ID: 7, UUID: "alias-3", ChainCode: 3}

	baseSess := s.open(base, s.epoch())
	aliasSess := s.open(alias, s.epoch())
	baseSess.up().Add(10)
	aliasSess.down().Add(200)
	s.add(alias, 5, 0)
	c := s.retain(alias)
	c.down.Add(1)
	s.release(c)

	got := s.snapshot()
	sort.Slice(got, func(i, j int) bool { return got[i].ChainCode < got[j].ChainCode })
	want := []core.UserTraffic{{ID: 7, Upload: 10}, {ID: 7, ChainCode: 3, Upload: 5, Download: 201}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("快照 = %+v，应为 %+v", got, want)
	}

	s.revoke([]int64{7})
	if s.live != 0 {
		t.Fatalf("按用户 ID 撤销应连别名的连接一起断，还剩 %d 条", s.live)
	}
}
