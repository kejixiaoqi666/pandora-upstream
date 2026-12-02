package service

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// 心跳里的出站组健康进会话内存、经 TransportFacts 给机器列表；每拍整份替换，不认的节点与非法条目丢掉。
func TestHeartbeatGroupHealthReachesFacts(t *testing.T) {
	ctx := context.Background()
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	serverID, inst := uuid.New(), uuid.New()
	known, stranger := uuid.New(), uuid.New()
	s, err := m.OpenInstanceVerified(ctx, serverID, inst, Hello{AppliedUsers: map[uuid.UUID]string{known: "u1-x"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.HandleHeartbeat(ctx, Heartbeat{Nodes: []NodeRuntime{
		{NodeID: known, Status: RuntimeRunning, OutboundGroups: []OutboundGroupMember{
			{Group: "best", Member: "jp", Up: false},
			{Group: "best", Member: "direct", Up: true},
			{Group: "best", Member: strings.Repeat("x", maxGroupNameBytes+1), Up: true},
			{Group: "", Member: "hk", Up: true},
		}},
		{NodeID: stranger, Status: RuntimeRunning, OutboundGroups: []OutboundGroupMember{{Group: "g", Member: "m", Up: true}}},
	}})
	got := m.TransportFacts(serverID)[inst].OutboundGroups
	if len(got) != 2 || got[0].NodeID != known || got[0].Member != "jp" || got[0].Up || got[1].Member != "direct" || !got[1].Up {
		t.Fatalf("组健康 = %+v", got)
	}
	// 下一拍不带组：整份替换成空
	s.HandleHeartbeat(ctx, Heartbeat{Nodes: []NodeRuntime{{NodeID: known, Status: RuntimeRunning}}})
	if got := m.TransportFacts(serverID)[inst].OutboundGroups; len(got) != 0 {
		t.Fatalf("没带组的一拍后应为空：%+v", got)
	}
}
