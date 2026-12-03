package service

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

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

func (b *accessBackend) AccessEnabled(context.Context) bool { return b.enabled }

func (b *accessBackend) IngestAccess(_ context.Context, _ uuid.UUID, r accesssvc.Report) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return 0, b.err
	}
	b.got = append(b.got, r)
	return b.skipped, nil
}

// switchedSink 是一个带开关的入账端口（access 模块的 Service 就是这个形状）；err 非 nil 时模拟读开关出错。
type switchedSink struct {
	on  bool
	err error
}

func (s *switchedSink) Enabled(context.Context) (bool, error) { return s.on && s.err == nil, s.err }

func (s *switchedSink) IngestAccess(context.Context, uuid.UUID, accesssvc.Report) (int, error) {
	return 0, nil
}

// 访问留证缺省关：入账端口装配了也不够，后台开关关着时面板不声明 access_v1，节点不上传；打开后新建的会话才协商。
func TestAccessNotNegotiatedWhileEvidenceSwitchIsOff(t *testing.T) {
	ctx := context.Background()
	svc := New(nil, nil, nil, nil)
	if svc.AccessEnabled(ctx) {
		t.Fatal("没装配入账端口不该算开")
	}
	sink := &switchedSink{on: false}
	svc.UseAccess(sink)
	if svc.AccessEnabled(ctx) {
		t.Fatal("开关关着不该算开")
	}
	// 会话层只认 AccessEnabled：这里用真 Service 的回答驱动协商
	open := func() *Session {
		b := &accessBackend{fakeBackend: newFakeBackend(), enabled: svc.AccessEnabled(ctx)}
		s, _ := NewSessionManager(b, nil, fastOptions()).Open(ctx, uuid.New(), Hello{Features: []string{FeatureAccessV1}})
		return s
	}
	if s := open(); s.accessV1 || slices.Contains(s.features, FeatureAccessV1) {
		t.Fatal("开关关着时不该向节点声明 access_v1")
	}
	sink.on = true
	if !svc.AccessEnabled(ctx) {
		t.Fatal("开关打开且端口装配了应算开")
	}
	if s := open(); !s.accessV1 || !slices.Contains(s.features, FeatureAccessV1) {
		t.Fatal("开关打开后新建的会话应协商 access_v1")
	}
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

// 建流时读开关出错按「声明」处理：不然这条流在下次重连前都不上传（面板重启时整批节点一起建流，读一次失败就是整批）。
// 每份上报进来时入账一侧还会再判开关，所以不会在开关关着时收。
func TestAccessNegotiatedWhenSwitchUnreadableAtOpen(t *testing.T) {
	ctx := context.Background()
	svc := New(nil, nil, nil, nil)
	svc.UseAccess(&switchedSink{err: errors.New("db timeout")})
	if !svc.AccessEnabled(ctx) {
		t.Fatal("建流时读开关出错应按开着声明 access_v1")
	}
}

// 开关切换提交后，只让协商结果与新值对不上、且节点声明过 access_v1 的会话收 reconnect 重连；其余不动。
func TestRenegotiateAccessReconnectsOnlyMismatchedSessions(t *testing.T) {
	ctx := context.Background()
	on := &accessBackend{fakeBackend: newFakeBackend(), enabled: false}
	m := NewSessionManager(on, nil, fastOptions())
	offered, _ := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureAccessV1}})
	notOffered, _ := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureUsersDelta}})
	on.enabled = true
	already, _ := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureAccessV1}})
	for _, s := range []*Session{offered, notOffered, already} {
		_ = pending(s)
	}

	reconnects := func(s *Session) int {
		n := 0
		for _, o := range pending(s) {
			if o.Kind == OutReconnect {
				n++
			}
		}
		return n
	}
	m.RenegotiateAccess(true)
	if got := reconnects(offered); got != 1 {
		t.Fatalf("关着时建的流在开关打开后应收 1 条 reconnect，得 %d", got)
	}
	waitFor(t, time.Second, func() bool { return errors.Is(offered.Err(), ErrSessionRenegotiate) }, "重协商的流以 ErrSessionRenegotiate 结束")
	if reconnects(notOffered) != 0 || notOffered.Err() != nil {
		t.Fatal("没声明 access_v1 的流不该动")
	}
	if reconnects(already) != 0 || already.Err() != nil {
		t.Fatal("已经协商上的流在开关打开时不该动")
	}

	// 关掉：已经协商上的那条要重连（重连后不再协商，节点停止上传）
	m.RenegotiateAccess(false)
	if got := reconnects(already); got != 1 {
		t.Fatalf("开关关掉后已协商的流应收 1 条 reconnect，得 %d", got)
	}
	if reconnects(notOffered) != 0 || notOffered.Err() != nil {
		t.Fatal("没声明 access_v1 的流不该动")
	}
}

// flipDuringOpen 模拟建流与开关切换交错：AccessEnabled 第一次被问时（建流读开关），开关已提交、监听方跑完 RenegotiateAccess(true)，
// 而这条流还没登记进 m.byServer。sawNew 为真表示这次读已经读到新值。
type flipDuringOpen struct {
	*accessBackend
	m      *Sessions
	sawNew bool
	flips  int
}

func (b *flipDuringOpen) AccessEnabled(context.Context) bool {
	if b.flips == 0 {
		b.flips++
		b.m.RenegotiateAccess(true)
	}
	return b.sawNew
}

// 建流读到旧值（关）之后、登记之前开关被打开：RenegotiateAccess 扫不到这条流，登记时按协商代数补判，让它重连；
// 读到的已经是新值时不多重连一次。
func TestRenegotiateAccessCoversSessionsStillOpening(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name          string
		sawNew        bool
		wantReconnect bool
	}{
		{"读到旧值", false, true},
		{"读到新值", true, false},
	} {
		b := &flipDuringOpen{accessBackend: &accessBackend{fakeBackend: newFakeBackend()}, sawNew: c.sawNew}
		m := NewSessionManager(b, nil, fastOptions())
		b.m = m
		s, err := m.Open(ctx, uuid.New(), Hello{Features: []string{FeatureAccessV1}})
		if err != nil {
			t.Fatal(err)
		}
		reconnect := slices.ContainsFunc(pending(s), func(o Outbound) bool { return o.Kind == OutReconnect })
		if reconnect != c.wantReconnect {
			t.Fatalf("%s：access_v1=%v，收到 reconnect=%v，期望 %v", c.name, s.accessV1, reconnect, c.wantReconnect)
		}
		if c.wantReconnect {
			waitFor(t, time.Second, func() bool { return errors.Is(s.Err(), ErrSessionRenegotiate) }, "补判的流以 ErrSessionRenegotiate 结束")
		}
	}
}
