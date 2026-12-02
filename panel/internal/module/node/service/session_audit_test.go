package service

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/google/uuid"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
)

// auditBackend 在假后端上加审计入账（AuditBackend）。
type auditBackend struct {
	*fakeBackend
	mu      sync.Mutex
	enabled bool
	err     error
	got     [][]accesssvc.AuditHit
}

func (b *auditBackend) AuditEnabled() bool { return b.enabled }

func (b *auditBackend) IngestAudit(_ context.Context, _ uuid.UUID, _ string, hits []accesssvc.AuditHit) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	b.got = append(b.got, hits)
	return nil
}

func auditAcks(ss []Outbound) []Outbound {
	var out []Outbound
	for _, o := range ss {
		if o.Kind == OutAuditAck {
			out = append(out, o)
		}
	}
	return out
}

// 面板装配了审计端口且节点声明了 audit_v1 才协商并在 Welcome 里回声；没协商的流发来的上报忽略、不回 ack。
func TestAuditNegotiatedOnlyWhenBothSidesSupportIt(t *testing.T) {
	ctx := context.Background()
	on := &auditBackend{fakeBackend: newFakeBackend(), enabled: true}
	m := NewSessionManager(on, nil, fastOptions())
	with, _ := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureAuditV1}})
	if !with.auditV1 || !slices.Contains(with.features, FeatureAuditV1) {
		t.Fatal("双方都支持应协商 audit_v1")
	}
	without, _ := m.Open(ctx, uuid.New(), Hello{})
	if without.auditV1 {
		t.Fatal("节点没声明不该协商")
	}
	off := &auditBackend{fakeBackend: newFakeBackend()}
	noSink, _ := NewSessionManager(off, nil, fastOptions()).Open(ctx, uuid.New(), Hello{Features: []string{FeatureAuditV1}})
	if noSink.auditV1 {
		t.Fatal("面板没装配审计端口不该协商")
	}
	noSink.HandleAudit(ctx, "r1", []accesssvc.AuditHit{{NodeUID: 1, AuditID: 1, Hits: 1}})
	if len(off.got) != 0 || len(auditAcks(pending(noSink))) != 0 {
		t.Fatal("没协商的流发来的上报应忽略，也不回 ack")
	}
}

// 入账成功或上报不合规回 ack；临时失败不回（节点 2 分钟后原样重发）。
func TestHandleAuditAckRules(t *testing.T) {
	ctx := context.Background()
	b := &auditBackend{fakeBackend: newFakeBackend(), enabled: true}
	s, _ := NewSessionManager(b, nil, fastOptions()).Open(ctx, uuid.New(), Hello{Features: []string{FeatureAuditV1}})
	_ = pending(s)

	s.HandleAudit(ctx, "r-ok", []accesssvc.AuditHit{{NodeUID: 7, AuditID: 3, Hits: 2}})
	if acks := auditAcks(pending(s)); len(acks) != 1 || acks[0].ReportID != "r-ok" || len(b.got) != 1 {
		t.Fatalf("入账成功应回 ack：%+v", acks)
	}
	b.err = accesssvc.ErrAuditInvalid
	s.HandleAudit(ctx, "r-bad", nil)
	if acks := auditAcks(pending(s)); len(acks) != 1 || acks[0].ReportID != "r-bad" {
		t.Fatalf("不合规也应回 ack：%+v", acks)
	}
	b.err = errors.New("db down")
	s.HandleAudit(ctx, "r-tmp", nil)
	if acks := auditAcks(pending(s)); len(acks) != 0 {
		t.Fatalf("临时失败不该回 ack：%+v", acks)
	}
}
