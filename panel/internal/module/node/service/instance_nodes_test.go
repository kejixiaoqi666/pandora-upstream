package service

import (
	"testing"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/repo"
)

func TestSummarizeInstanceNodes(t *testing.T) {
	str := func(s string) *string { return &s }
	instA, instB, instC := uuid.New(), uuid.New(), uuid.New()
	n1, n2, n3, gone := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	desired := map[uuid.UUID]string{n1: "s1", n2: "s2"}
	skipped := map[uuid.UUID]struct{}{n3: {}}
	states := []repo.InstanceNodeState{
		// A：n1 跟上、在跑；n2 回执的是旧版、降级，且报过装不上当前这一版
		{InstanceID: instA, NodeID: n1, RuntimeStatus: str(RuntimeRunning), AppliedSHA256: str("s1")},
		{InstanceID: instA, NodeID: n2, RuntimeStatus: str(RuntimeDegraded), AppliedSHA256: str("old"), FailedSHA256: str("s2")},
		// A：已不在期望里的节点只数运行状态，旧的失败不算装不上
		{InstanceID: instA, NodeID: gone, RuntimeStatus: str(RuntimeDown), FailedSHA256: str("x")},
		// B：n2 失败的是更早的版本，不算装不上；没报运行状态
		{InstanceID: instB, NodeID: n2, AppliedSHA256: str("s2"), FailedSHA256: str("older")},
		// 不在机器列表里的实例忽略
		{InstanceID: uuid.New(), NodeID: n1, RuntimeStatus: str(RuntimeRunning), AppliedSHA256: str("s1")},
	}
	got := summarizeInstanceNodes([]uuid.UUID{instA, instB, instC}, states, desired, skipped)
	want := map[uuid.UUID]InstanceNodeSummary{
		instA: {Expected: 3, Running: 1, Degraded: 1, Down: 1, ConfigCurrent: 1, ConfigLagging: 2, ConfigFailed: 1},
		instB: {Expected: 3, ConfigCurrent: 1, ConfigLagging: 2},
		instC: {Expected: 3, ConfigLagging: 3},
	}
	if len(got) != len(want) {
		t.Fatalf("实例数 = %d，想要 %d", len(got), len(want))
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("实例 %v = %+v，想要 %+v", id, got[id], w)
		}
	}
}
