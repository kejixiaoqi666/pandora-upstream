package service

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/google/uuid"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
)

// accessBackend 在假后端上加访问留证入账（AccessBackend）。
type accessBackend struct {
	*fakeBackend
	mu      sync.Mutex
	enabled bool
	err     error
	skipped int
	got     []accesssvc.Report
}

func (b *accessBackend) AccessEnabled() bool { return b.enabled }

func (b *accessBackend) IngestAccess(_ context.Context, _ uuid.UUID, r accesssvc.Report) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return 0, b.err
	}
	b.got = append(b.got, r)
	return b.skipped, nil
}

func accessAcks(ss []Outbound) []Outbound {
	var out []Outbound
	for _, o := range ss {
		if o.Kind == OutAccessAck {
			out = append(out, o)
		}
	}
	return out
}

// 面板装配了入账端口且节点声明了 access_v1 才协商；缺一个就不协商，这条流发来的上报也被忽略。
func TestAccessNegotiatedOnlyWhenBothSidesSupportIt(t *testing.T) {
	ctx := context.Background()
	on := &accessBackend{fakeBackend: newFakeBackend(), enabled: true}
	m := NewSessionManager(on, nil, fastOptions())
	with, _ := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureUsersDelta, FeatureAccessV1}})
	if !with.accessV1 {
		t.Fatal("双方都支持应协商 access_v1")
	}
	without, _ := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureUsersDelta}})
	if without.accessV1 {
		t.Fatal("节点没声明不该协商")
	}
	off := &accessBackend{fakeBackend: newFakeBackend(), enabled: false}
	m2 := NewSessionManager(off, nil, fastOptions())
	noSink, _ := m2.Open(ctx, uuid.New(), Hello{Features: []string{FeatureAccessV1}})
	if noSink.accessV1 {
		t.Fatal("面板没装配入账端口不该协商")
	}
	noSink.HandleAccess(ctx, "r1", accesssvc.Report{})
	if len(off.got) != 0 || len(accessAcks(pending(noSink))) != 0 {
		t.Fatal("没协商的流发来的上报应忽略，也不回 ack")
	}
}

// 入账成功回 ack；上报本身不合规也回 ack（免得节点无限重发）；临时失败不回 ack（节点会重发）。
func TestHandleAccessAcksOnSuccessAndInvalidButNotOnTransientFailure(t *testing.T) {
	ctx := context.Background()
	b := &accessBackend{fakeBackend: newFakeBackend(), enabled: true}
	m := NewSessionManager(b, nil, fastOptions())
	s, _ := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureAccessV1}})
	_ = pending(s)

	s.HandleAccess(ctx, "r-ok", accesssvc.Report{})
	if acks := accessAcks(pending(s)); len(acks) != 1 || acks[0].ReportID != "r-ok" {
		t.Fatalf("成功应回 ack：%+v", acks)
	}
	b.err = accesssvc.ErrReportInvalid
	s.HandleAccess(ctx, "r-bad", accesssvc.Report{})
	if acks := accessAcks(pending(s)); len(acks) != 1 || acks[0].ReportID != "r-bad" {
		t.Fatalf("不合规也应回 ack：%+v", acks)
	}
	b.err = errors.New("db down")
	s.HandleAccess(ctx, "r-fail", accesssvc.Report{})
	if acks := accessAcks(pending(s)); len(acks) != 0 {
		t.Fatalf("临时失败不该回 ack：%+v", acks)
	}
}
