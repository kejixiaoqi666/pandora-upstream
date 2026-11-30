package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
)

// transportBackend 在假后端上加传输优先序（TransportPolicyBackend）。
type transportBackend struct {
	*fakeBackend
	order []string
	err   error
}

func (b *transportBackend) TransportOrder(context.Context) ([]string, error) { return b.order, b.err }

// 后端给了优先序：Welcome 带上；读失败：Welcome 不带、建流照常；后端没实现：不带。
func TestOpenWelcomeCarriesTransportOrder(t *testing.T) {
	ctx := context.Background()
	b := &transportBackend{fakeBackend: newFakeBackend(), order: []string{TransportWebSocket, TransportGRPC, TransportHTTPS}}
	m := NewSessionManager(b, nil, fastOptions())
	s, err := m.Open(ctx, uuid.New(), Hello{Transport: TransportWebSocket})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if out := nextNow(t, s, time.Second); !slices.Equal(out.Welcome.TransportOrder, b.order) {
		t.Fatalf("Welcome.TransportOrder = %v", out.Welcome.TransportOrder)
	}

	b.err = errors.New("db down")
	s2, err := m.Open(ctx, uuid.New(), Hello{})
	if err != nil {
		t.Fatalf("读优先序失败不该挡建流：%v", err)
	}
	if out := nextNow(t, s2, time.Second); out.Welcome.TransportOrder != nil {
		t.Fatalf("读失败时不该带优先序：%v", out.Welcome.TransportOrder)
	}

	plain := NewSessionManager(newFakeBackend(), nil, fastOptions())
	s3, _ := plain.Open(ctx, uuid.New(), Hello{})
	if out := nextNow(t, s3, time.Second); out.Welcome.TransportOrder != nil {
		t.Fatal("后端没实现时不该带优先序")
	}
}

// Transports 按实例列出在途会话的通道；没有在途会话为空表；sessionTransport 主实例优先。
func TestSessionsTransports(t *testing.T) {
	ctx := context.Background()
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	serverID, other := uuid.New(), uuid.New()
	if _, err := m.OpenInstanceVerified(ctx, serverID, other, Hello{Transport: TransportHTTPS, ConfiguredTransports: []string{TransportGRPC, TransportWebSocket, TransportHTTPS}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := m.Transports(serverID); len(got) != 1 || got[other] != TransportHTTPS {
		t.Fatalf("Transports = %v", got)
	}
	facts := m.TransportFacts(serverID)
	svc := &Service{sessions: m}
	if got := facts[other].Current; got != TransportHTTPS {
		t.Fatalf("当前通道 = %q", got)
	}
	if !slices.Equal(facts[other].Configured, []string{TransportGRPC, TransportWebSocket, TransportHTTPS}) {
		t.Fatalf("配置通道 = %v", facts[other].Configured)
	}
	if got := svc.configuredTransports(serverID); !slices.Equal(got, facts[other].Configured) {
		t.Fatalf("后台配置通道 = %v", got)
	}
	if got := svc.sessionTransport(serverID); got != TransportHTTPS {
		t.Fatalf("只有一台加进来的机器时应取它：%q", got)
	}
	if _, err := m.OpenInstanceVerified(ctx, serverID, serverID, Hello{Transport: TransportGRPC}, nil); err != nil {
		t.Fatal(err)
	}
	if got := svc.sessionTransport(serverID); got != TransportGRPC {
		t.Fatalf("主实例在时应取主实例：%q", got)
	}
	if got := m.Transports(uuid.New()); len(got) != 0 {
		t.Fatalf("没有在途会话应为空：%v", got)
	}
	if got := (&Service{}).sessionTransport(serverID); got != "" {
		t.Fatalf("没装配会话层应为空：%q", got)
	}
}

// TransportFacts 带上协商到的能力与「报没报 DNS 托管商清单」，后台机器列表按它说明能力（capabilities.go）。
func TestTransportFactsCarryCapabilities(t *testing.T) {
	ctx := context.Background()
	m := NewSessionManager(newFakeBackend(), nil, fastOptions())
	serverID, newer, older := uuid.New(), uuid.New(), uuid.New()
	if _, err := m.OpenInstanceVerified(ctx, serverID, newer, Hello{Features: []string{FeatureHy2Hop, FeatureDefenseV1, featureDNSProviders, dnsProviderPrefix + "cloudflare"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := m.OpenInstanceVerified(ctx, serverID, older, Hello{Features: []string{"unknown_feature"}}, nil); err != nil {
		t.Fatal(err)
	}
	facts := m.TransportFacts(serverID)
	if f := facts[newer]; !f.DNSKnown || !slices.Contains(f.Features, FeatureHy2Hop) || !slices.Contains(f.Features, FeatureDefenseV1) {
		t.Fatalf("新版机器的能力 = %+v", f)
	}
	if f := facts[older]; f.DNSKnown || len(f.Features) != 0 {
		t.Fatalf("旧版机器不该有能力（面板不认的能力名不算）：%+v", f)
	}
}
