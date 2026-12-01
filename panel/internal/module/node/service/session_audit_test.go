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

func (b *auditBackend) IngestAudit(_ context.Context, _ uuid.UUID, _ string, hits []accesssvc.AuditHit) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return 0, b.err
	}
	b.got = append(b.got, hits)
	return 0, nil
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

// 面板装了审计端口且节点声明了 audit_v1 才协商；没协商的流发来的上报忽略、不回 ack。
func TestAuditNegotiatedOnlyWhenBothSidesSupportIt(t *testing.T) {
	ctx := context.Background()
	on := &auditBackend{fakeBackend: newFakeBackend(), enabled: true}
	m := NewSessionManager(on, nil, fastOptions())
	with, _ := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureAudit}})
	if !with.auditV1 || !slices.Contains(with.features, FeatureAudit) {
		t.Fatal("双方都支持应协商 audit_v1")
	}
	without, _ := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureUsersDelta}})
	if without.auditV1 {
		t.Fatal("节点没声明不该协商")
	}
	off := &auditBackend{fakeBackend: newFakeBackend(), enabled: false}
	noSink, _ := NewSessionManager(off, nil, fastOptions()).Open(ctx, uuid.New(), Hello{Features: []string{FeatureAudit}})
	if noSink.auditV1 || slices.Contains(noSink.features, FeatureAudit) {
		t.Fatal("面板没装审计端口不该协商")
	}
	_ = pending(noSink)
	noSink.HandleAudit(ctx, "r1", []accesssvc.AuditHit{{NodeUID: 1, AuditID: 1, Hits: 1}})
	if len(off.got) != 0 || len(auditAcks(pending(noSink))) != 0 {
		t.Fatal("没协商的流发来的上报应忽略，也不回 ack")
	}

	// 真 Service：装了端口才算开
	svc := New(nil, nil, nil, nil)
	if svc.AuditEnabled() {
		t.Fatal("没装审计端口不该算开")
	}
	svc.UseAudit(nil)
	if svc.AuditEnabled() {
		t.Fatal("装了 nil 不该算开")
	}
}

// 入账成功与不合规回 ack（不合规的重发也没用）；临时失败不回，节点按同一 report_id 重发。
func TestHandleAuditAcksOnSuccessAndInvalidButNotOnTransientFailure(t *testing.T) {
	ctx := context.Background()
	b := &auditBackend{fakeBackend: newFakeBackend(), enabled: true}
	s, _ := NewSessionManager(b, nil, fastOptions()).Open(ctx, uuid.New(), Hello{Features: []string{FeatureAudit}})
	_ = pending(s)
	hits := []accesssvc.AuditHit{{NodeUID: 7, AuditID: 2, Hits: 9}}

	s.HandleAudit(ctx, "r-ok", hits)
	if acks := auditAcks(pending(s)); len(acks) != 1 || acks[0].ReportID != "r-ok" {
		t.Fatalf("成功应回 ack：%+v", acks)
	}
	if len(b.got) != 1 || b.got[0][0] != hits[0] {
		t.Fatalf("命中应原样交给入账：%+v", b.got)
	}
	b.err = accesssvc.ErrAuditInvalid
	s.HandleAudit(ctx, "r-bad", hits)
	if acks := auditAcks(pending(s)); len(acks) != 1 || acks[0].ReportID != "r-bad" {
		t.Fatalf("不合规也应回 ack：%+v", acks)
	}
	b.err = errors.New("db down")
	s.HandleAudit(ctx, "r-fail", hits)
	if acks := auditAcks(pending(s)); len(acks) != 0 {
		t.Fatalf("临时失败不该回 ack：%+v", acks)
	}
}
