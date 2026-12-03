package service

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// 心跳带的出站组健康经会话交到后台机器列表（TransportFacts → InstanceView）：只留这条会话在服务的节点，
// 空名、超长名丢掉，一拍至多 maxGroupMembersPerBeat 条；下一拍整份替换（没带就清空），不沿用旧数据。
func TestHeartbeatGroupHealthKeptPerSession(t *testing.T) {
	b := newFakeBackend()
	b.setRosters(rosterServerID, []NodeRoster{mkRoster(nodeA, "v1", 1, 2)})
	m, s := openRosterSession(t, b, Hello{})
	drainSession(t, s)
	ctx := context.Background()
	groupsOf := func() []string {
		t.Helper()
		facts := m.TransportFacts(rosterServerID)
		if len(facts) != 1 {
			t.Fatalf("应有一条在途会话：%v", facts)
		}
		var out []string
		for _, f := range facts {
			for _, g := range f.OutboundGroups {
				out = append(out, fmt.Sprintf("%s/%s/%s:%v", g.NodeID, g.Group, g.Member, g.Up))
			}
		}
		return out
	}
	s.HandleHeartbeat(ctx, Heartbeat{Nodes: []NodeRuntime{
		{NodeID: nodeA, OutboundGroups: []OutboundGroupMember{
			{Group: "g", Member: "a", Up: true}, {Group: "g", Member: "b", Up: false},
			{Group: "", Member: "c"}, {Group: "g", Member: strings.Repeat("x", maxGroupNameBytes+1)},
		}},
		{NodeID: uuid.New(), OutboundGroups: []OutboundGroupMember{{Group: "g", Member: "intruder", Up: true}}},
	}})
	assertStringsEqual(t, groupsOf(), nodeA.String()+"/g/a:true", nodeA.String()+"/g/b:false")

	many := make([]OutboundGroupMember, maxGroupMembersPerBeat+10)
	for i := range many {
		many[i] = OutboundGroupMember{Group: "g", Member: fmt.Sprint(i), Up: true}
	}
	s.HandleHeartbeat(ctx, Heartbeat{Nodes: []NodeRuntime{{NodeID: nodeA, OutboundGroups: many}}})
	if got := len(groupsOf()); got != maxGroupMembersPerBeat {
		t.Fatalf("一拍至多留 %d 条，留了 %d", maxGroupMembersPerBeat, got)
	}
	s.HandleHeartbeat(ctx, Heartbeat{Nodes: []NodeRuntime{{NodeID: nodeA}}})
	if got := groupsOf(); len(got) != 0 {
		t.Fatalf("没带组的一拍应清空：%v", got)
	}
}

func assertStringsEqual(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("得 %v，期望 %v", got, want)
	}
}
