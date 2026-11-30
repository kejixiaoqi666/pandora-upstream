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
