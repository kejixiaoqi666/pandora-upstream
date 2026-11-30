package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

// 同一服务器的不同机器各占一条流，互不取代；同一台机器的新流才取代旧流。
func TestOpenInstancesCoexist(t *testing.T) {
	b := newFakeBackend()
	m := NewSessionManager(b, nil, fastOptions())
	ctx := context.Background()
	srv, instA, instB := uuid.New(), uuid.New(), uuid.New()

	a1, err := m.OpenInstanceVerified(ctx, srv, instA, Hello{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b1, err := m.OpenInstanceVerified(ctx, srv, instB, Hello{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.Len() != 2 || !m.Online(srv) || len(m.sessionsOf(srv)) != 2 {
		t.Fatalf("两台机器应同时在线：Len=%d", m.Len())
	}
	if len(m.onlineIDs()) != 1 {
		t.Fatalf("按服务器去重后只有 1 台服务器：%v", m.onlineIDs())
	}

	// 同一台机器的新流取代它自己的旧流，另一台不受影响
	a2, err := m.OpenInstanceVerified(ctx, srv, instA, Hello{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a1.Next(ctx); !errors.Is(err, ErrSessionSuperseded) {
		t.Fatalf("同一台机器的旧流应被取代，得 %v", err)
	}
	if m.Len() != 2 {
		t.Fatalf("取代后仍是 2 条流，得 %d", m.Len())
	}
	select {
	case <-b1.Done():
		t.Fatal("另一台机器的流不该被关")
	default:
	}

	// 只吊销一台：另一台的流照旧
	m.TombstoneInstance(srv, instB, TombstoneIdentityRevoked)
	select {
	case <-b1.Done():
	default:
		// Tombstone 发出后才结束，先把排队的消息取完
		for {
			if _, err := b1.Next(ctx); err != nil {
				if !errors.Is(err, ErrSessionTombstoned) {
					t.Fatalf("被吊销的机器应以 Tombstone 结束，得 %v", err)
				}
				break
			}
		}
	}
	select {
	case <-a2.Done():
		t.Fatal("没被吊销的机器不该被断流")
	default:
	}

	// 全服务器 Tombstone 断掉剩下的
	m.Tombstone(srv, TombstoneIdentityRevoked)
}

// 加进来的机器回的配置回执要带上它的实例号（RecordConfigAck 据此写这台机器自己那行）；
// 11-10 上线验收发现 HandleConfigAck 漏了 withInstance，每台机器的回执列一直是空的。
func TestConfigAckCarriesInstance(t *testing.T) {
	b := newFakeBackend()
	docA := mkDoc(nodeA, 'a')
	b.setConfigs(rosterServerID, []NodeConfigDoc{docA})
	m := NewSessionManager(b, nil, fastOptions())
	ctx := context.Background()
	inst := uuid.New()

	s, err := m.OpenInstanceVerified(ctx, rosterServerID, inst, Hello{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = nextNow(t, s, time.Second) // Welcome
	if cfg := nextNow(t, s, time.Second); cfg.Kind != OutConfig {
		t.Fatalf("应有 Config 待出队，得 %v", cfg.Kind)
	}
	s.HandleConfigAck(ctx, ConfigAck{NodeID: nodeA, SHA256: docA.SHA256, Phase: ConfigSwitched})
	if len(b.ackInstances) != 1 || b.ackInstances[0] != inst {
		t.Fatalf("回执应带实例号 %s，得 %v", inst, b.ackInstances)
	}
}
