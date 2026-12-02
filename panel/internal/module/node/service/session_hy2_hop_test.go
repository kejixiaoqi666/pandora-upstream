package service

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 只替换配置读取；重算调度、会话能力与发送队列都走生产实现。
type hopSessionBackend struct {
	*fakeBackend
	svc *Service
	nid uuid.UUID
}

func (b *hopSessionBackend) ServerConfigs(_ context.Context, ids []uuid.UUID) (map[uuid.UUID][]NodeConfigDoc, error) {
	out := make(map[uuid.UUID][]NodeConfigDoc)
	for _, id := range ids {
		tag := byte('a')
		if !b.svc.hy2HopSupported(id) {
			tag = 'b'
		}
		out[id] = []NodeConfigDoc{mkDoc(b.nid, tag)}
	}
	return out, nil
}

func TestHy2HopSessionChangesPushConfig(t *testing.T) {
	b := &hopSessionBackend{fakeBackend: newFakeBackend(), svc: &Service{}, nid: uuid.New()}
	m := NewSessionManager(b, nil, fastOptions())
	b.svc.UseSessions(m)
	sid := uuid.New()
	fresh, err := m.OpenInstanceVerified(t.Context(), sid, sid, Hello{Features: []string{FeatureHy2Hop}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close(ErrSessionPeerGone)
	want := func(tag byte) {
		t.Helper()
		for {
			msg := nextNow(t, fresh, time.Second)
			if msg.Kind == OutConfig {
				if len(msg.Config.Nodes) != 1 || msg.Config.Nodes[0].SHA256 != mkDoc(b.nid, tag).SHA256 {
					t.Fatalf("实际下发摘要错误: %+v，期望 %c", msg.Config.Nodes, tag)
				}
				return
			}
		}
	}
	want('a')
	m.takeDirty()
	// 只启动重算循环，不启动纪元轮询：证明能力变化本身足以驱动下发。
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); m.rounds(ctx) }()
	defer func() { cancel(); <-done }()
	old, err := m.OpenInstanceVerified(t.Context(), sid, uuid.New(), Hello{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close(ErrSessionPeerGone)
	want('b')
	old.Close(ErrSessionPeerGone)
	want('a')
}

func TestHy2HopSessionChangesScheduleConfig(t *testing.T) {
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	sid := uuid.New()
	fresh, err := m.OpenInstanceVerified(t.Context(), sid, sid, Hello{Features: []string{FeatureHy2Hop}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close(ErrSessionPeerGone)
	m.takeDirty()
	old, err := m.OpenInstanceVerified(t.Context(), sid, uuid.New(), Hello{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close(ErrSessionPeerGone)
	if _, config := m.takeDirty(); !config {
		t.Fatal("旧实例接入后未安排重算，其他实例会保留跳跃文档")
	}
	old.Close(ErrSessionPeerGone)
	if _, config := m.takeDirty(); !config {
		t.Fatal("旧实例退出后未安排重算，其他实例无法恢复跳跃文档")
	}
}
