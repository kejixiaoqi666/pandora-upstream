package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestSessionDiagnosticsMatchedAck(t *testing.T) {
	now := time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC)
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	m.now = func() time.Time { return now }
	id := uuid.New()
	s := newSession(context.Background(), m, id, "diag", Hello{Features: []string{FeatureUsersDelta, "private-unknown"}, Transport: TransportHTTPS})
	m.byServer[id] = map[uuid.UUID]*Session{id: s}
	r := mkRoster(nodeA, "v1", 1)
	st := &rosterState{}
	st.shiftSent(&r, now, time.Minute)
	st.latest = &r
	s.nodes[nodeA] = st
	s.cfgWant[nodeA] = "cfg"
	s.cfgSeq = 7
	s.usersSeq = 8
	now = now.Add(2 * time.Second)
	got := m.Diagnostics()
	if got.PendingUsers != 1 || got.OldestUsersWait != 2*time.Second || got.Features["private-unknown"] != 0 || got.ConfigSeq != 7 {
		t.Fatalf("%+v", got)
	}
	s.HandleUsersAck(UsersAck{NodeID: nodeA, Version: "wrong", OK: true})
	if !m.Diagnostics().LastUsersAckAt.IsZero() {
		t.Fatal("错误版本不应产生延迟样本")
	}
	st.shiftSent(&r, now, time.Minute) // 同版本重发不清掉起点
	st.latest = &r
	now = now.Add(time.Second)
	s.HandleUsersAck(UsersAck{NodeID: nodeA, Version: r.Version, OK: true})
	got = m.Diagnostics()
	if got.PendingUsers != 0 || got.LastUsersAck != 3*time.Second {
		t.Fatalf("%+v", got)
	}
	s.Close(nil)
	if m.Diagnostics().Sessions != 0 {
		t.Fatal("结束的会话不能计入")
	}
}

// 节点被拿掉期间不算在等名单回执（ok 回执被忽略、确认版本一直为空；名单变了还会发全量给节点端的占位节点）；
// 加回后补发的全量从出队时起算，回执延迟也按它。
func TestSessionDiagnosticsSkipsDroppedNode(t *testing.T) {
	clk := newFakeClock()
	b := newFakeBackend()
	b.setConfigs(rosterServerID, []NodeConfigDoc{realignA, realignB})
	b.setRosters(rosterServerID, []NodeRoster{realignV1, realignW1})
	m, s := openRosterSessionWith(t, b, Hello{
		AppliedConfigs: map[uuid.UUID]string{nodeA: realignA.SHA256, nodeB: realignB.SHA256},
		AppliedUsers:   map[uuid.UUID]string{nodeA: realignV1.Version, nodeB: realignW1.Version},
	}, fastOptions(), clk)
	peer := &rosterPeer{users: map[uuid.UUID]string{nodeA: realignV1.Version, nodeB: realignW1.Version}}
	c := &realignCase{t: t, m: m, s: s, peer: peer}
	peer.sync(t, s)
	c.rosters(realignV2)
	peer.sync(t, s)

	clk.Add(time.Hour)
	c.config(realignB)
	peer.sync(t, s)
	c.rosters(realignV3)
	msgs, acks := peer.deliver(s)
	wantKinds(t, "拿掉期间名单变了", msgs, "full:u1-v3")
	for _, a := range acks {
		s.HandleUsersAck(a)
	}
	clk.Add(time.Hour)
	if got := m.Diagnostics(); got.PendingUsers != 0 || got.OldestUsersWait != 0 {
		t.Fatalf("拿掉的节点不应算在等：%+v", got)
	}

	c.config(realignA, realignB)
	_, acks = peer.deliver(s)
	clk.Add(2 * time.Second)
	if got := m.Diagnostics(); got.PendingUsers != 1 || got.OldestUsersWait != 2*time.Second {
		t.Fatalf("加回后补发的全量应从出队起算 2s：%+v", got)
	}
	for _, a := range acks {
		s.HandleUsersAck(a)
	}
	if got := m.Diagnostics(); got.PendingUsers != 0 || got.LastUsersAck != 2*time.Second {
		t.Fatalf("回执后不再等，延迟按补发算 2s：%+v", got)
	}
}
