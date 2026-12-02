package node

import (
	"testing"

	"github.com/aegispanel/nodeagent/core"
)

// groupKernel 在假内核上加出站组健康：按 tag 预置。
type groupKernel struct {
	*fakeKernel
	health map[string][]core.GroupMemberHealth
}

func (k *groupKernel) GroupHealth(tag string) []core.GroupMemberHealth { return k.health[tag] }

func TestHeartbeatCarriesGroupHealth(t *testing.T) {
	k := &groupKernel{fakeKernel: newFakeKernel(), health: map[string][]core.GroupMemberHealth{
		"in-a": {{Group: "best", Member: "jp", Up: false}, {Group: "best", Member: "direct", Up: true}},
	}}
	ts := newTestServer(t, k, "")
	n := &Node{id: "node-a", tag: "in-a"}
	if got := ts.groupHealth(n); got != nil {
		t.Fatalf("入站没起来不该报组健康：%v", got)
	}
	n.started = true
	got := ts.groupHealth(n)
	if len(got) != 2 || got[0].GetMember() != "jp" || got[0].GetUp() || got[1].GetGroup() != "best" || !got[1].GetUp() {
		t.Fatalf("组健康转换不对：%v", got)
	}
	if ts.groupHealth(&Node{id: "node-b", tag: "in-b", started: true}) != nil {
		t.Fatal("没用组的入站应为空")
	}
}
