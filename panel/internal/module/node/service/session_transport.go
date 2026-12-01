package service

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"go.uber.org/zap"

	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 节点通道的传输优先序：后台设在 settings（node.transport_order），面板在 Welcome 里下发（Welcome.TransportOrder），
// 节点按它排三条通道（gRPC / WebSocket / HTTPS）的先后；改了以后各节点下一次建流时生效。
// 装配：app 里 `nodeSvc.UseTransportPolicy(settingsSvc)`。

// TransportPolicy 是 settings 的传输优先序读取面（只要这一个方法）。
type TransportPolicy interface {
	NodeTransportOrder(ctx context.Context) ([]string, error)
}

// UseTransportPolicy 注入传输优先序的来源。
func (s *Service) UseTransportPolicy(p TransportPolicy) { s.transport = p }

// TransportPolicyBackend 是 SessionBackend 的可选扩展：实现了才会在 Welcome 里带传输优先序。
type TransportPolicyBackend interface {
	TransportOrder(ctx context.Context) ([]string, error)
}

var _ TransportPolicyBackend = (*Service)(nil)

// TransportOrder 实现 TransportPolicyBackend：转给 settings；没装配时为空（节点按自己的顺序）。
func (s *Service) TransportOrder(ctx context.Context) ([]string, error) {
	if s.transport == nil {
		return nil, nil
	}
	return s.transport.NodeTransportOrder(ctx)
}

// loadTransportOrder 建流时读一次优先序；后端没实现或读失败时为空，只记日志，不挡建流。
func (m *Sessions) loadTransportOrder(ctx context.Context) []string {
	be, ok := m.b.(TransportPolicyBackend)
	if !ok {
		return nil
	}
	order, err := be.TransportOrder(ctx)
	if err != nil {
		plog.From(ctx).Warn("读取节点通道传输优先序失败，Welcome 不带", zap.Error(err))
		return nil
	}
	return order
}

// SessionTransportFacts 是一台在线机器的通道事实：Configured 只含种类，不含节点地址。
type SessionTransportFacts struct {
	Current    string
	Configured []string
	// Features 是这台机器与面板协商下来的可选能力（Hello.features ∩ panelFeatures）
	Features []string
	// DNSKnown：节点端报了自己认哪些 DNS-01 托管商（旧版不报）
	DNSKnown bool
	// AccessOffered：节点在 Hello 里声明了 access_v1（Features 里没有它时，据此区分「节点不支持」与「建流时面板没开」）
	AccessOffered bool
	// OutboundGroups 是这台机器最近一拍心跳报的出站组成员健康
	OutboundGroups []NodeGroupMember
}

// TransportFacts 实现 SessionControl：按实例返回当前与配置的通道；在结束中的不算。
func (m *Sessions) TransportFacts(serverID uuid.UUID) map[uuid.UUID]SessionTransportFacts {
	out := map[uuid.UUID]SessionTransportFacts{}
	for _, s := range m.sessionsOf(serverID) {
		if !s.Ending() {
			out[s.instanceID] = SessionTransportFacts{Current: s.transport, Configured: slices.Clone(s.configuredTransports), Features: slices.Clone(s.features), DNSKnown: s.dnsKnown, AccessOffered: s.accessOffered, OutboundGroups: s.groupHealth()}
		}
	}
	return out
}

// Transports 实现 SessionControl：这台服务器各在途会话（按实例 id）实际走的通道；在结束中的不算，没有在途会话返回空表。
func (m *Sessions) Transports(serverID uuid.UUID) map[uuid.UUID]string {
	out := map[uuid.UUID]string{}
	for _, s := range m.sessionsOf(serverID) {
		if !s.Ending() {
			out[s.instanceID] = s.transport
		}
	}
	return out
}

// configuredTransports 给后台显示：主实例优先，否则实例 id 最小的；没有在途会话为空。
func (s *Service) configuredTransports(serverID uuid.UUID) []string {
	if s.sessions == nil {
		return nil
	}
	fs := s.sessions.TransportFacts(serverID)
	if f, ok := fs[serverID]; ok {
		return f.Configured
	}
	var best uuid.UUID
	var out []string
	for id, f := range fs {
		if out == nil || sessionCmpID(id, best) < 0 {
			best, out = id, f.Configured
		}
	}
	return out
}

// sessionTransport 是后台显示用的「这台服务器在用的通道」：主实例优先，否则实例 id 最小的；没装配会话层或没有在途会话为空。
func (s *Service) sessionTransport(serverID uuid.UUID) string {
	if s.sessions == nil {
		return ""
	}
	ts := s.sessions.Transports(serverID)
	if t, ok := ts[serverID]; ok {
		return t
	}
	var best uuid.UUID
	out := ""
	for id, t := range ts {
		if out == "" || sessionCmpID(id, best) < 0 {
			best, out = id, t
		}
	}
	return out
}
