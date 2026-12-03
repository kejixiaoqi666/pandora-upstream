package service

import (
	"context"
	"slices"
	"strings"

	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 节点通道的传输优先序（node 组）：节点连面板有 gRPC、WebSocket、HTTPS 三条通道互备，这里定先用哪条、不通时按什么顺序换。
// 面板在 Welcome 里下发（Welcome.transport_policy），节点建流时按它排序；改了以后各节点下一次建流（重连）时生效，
// 在途的流不打断。三条都必须在列（只定顺序，不做「禁用某条」）。

const (
	keyNodeTransportOrder     = "node.transport_order" // []string，缺省 DefaultNodeTransportOrder()，必须是三条通道的一个排列
	auditNodeTransportChanged = "node.transport_changed"
)

// 节点通道的三种传输名（与 node service 的 TransportGRPC / TransportWebSocket / TransportHTTPS、proto 的 Transport 同名）。
const (
	NodeTransportGRPC      = "grpc"
	NodeTransportWebSocket = "websocket"
	NodeTransportHTTPS     = "https"
)

// nodeTransports 是全部传输名（缺省顺序）。
var nodeTransports = []string{NodeTransportGRPC, NodeTransportWebSocket, NodeTransportHTTPS}

// DefaultNodeTransportOrder 是缺省优先序：gRPC 主用，其次 WebSocket，最后 HTTPS 长轮询。
func DefaultNodeTransportOrder() []string { return slices.Clone(nodeTransports) }

// NodeTransportOrder 读节点通道的传输优先序；库里的值解不开当内部错误返回（调用方按缺省处理与否自己定）。
func (s *Service) NodeTransportOrder(ctx context.Context) ([]string, error) {
	vals, err := s.store.Values(ctx, []string{keyNodeTransportOrder})
	if err != nil {
		return nil, err
	}
	order, err := decodeOr(vals, keyNodeTransportOrder, DefaultNodeTransportOrder())
	if err != nil {
		return nil, err
	}
	if msg := validateNodeTransportOrder(order); msg != "" {
		// 库里的值不合规（手改过）：按缺省，不让节点建流失败
		return DefaultNodeTransportOrder(), nil
	}
	return order, nil
}

// SetNodeTransportOrder 保存传输优先序（要三条通道的一个排列，名字不分大小写、去首尾空白）。没变化不写不审计。
func (s *Service) SetNodeTransportOrder(ctx context.Context, order []string) error {
	norm := normalizeTransportOrder(order)
	if msg := validateNodeTransportOrder(norm); msg != "" {
		return errs.Invalid(map[string]string{"transport_order": msg})
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		vals, err := s.store.LockValues(ctx, []string{keyNodeTransportOrder})
		if err != nil {
			return err
		}
		old, err := decodeOr(vals, keyNodeTransportOrder, DefaultNodeTransportOrder())
		if err != nil {
			return err
		}
		if slices.Equal(old, norm) {
			return nil
		}
		if err := s.writeChanges(ctx, []change{{key: keyNodeTransportOrder, value: norm}}); err != nil {
			return err
		}
		return s.writeAudit(ctx, auditNodeTransportChanged, auditResourceSettings, map[string]any{
			"group":  "node",
			"before": map[string]any{keyNodeTransportOrder: old},
			"after":  map[string]any{keyNodeTransportOrder: norm},
		})
	})
}

// normalizeTransportOrder 把通道名转小写、去首尾空白。
func normalizeTransportOrder(order []string) []string {
	norm := make([]string, len(order))
	for i, t := range order {
		norm[i] = strings.ToLower(strings.TrimSpace(t))
	}
	return norm
}

// validateNodeTransportOrder 要求 order 恰好是三条通道各一次；不合规返回给运营看的文案。
func validateNodeTransportOrder(order []string) string {
	if len(order) != len(nodeTransports) {
		return "必须把 gRPC、WebSocket、HTTPS 三条通道都排进去，各一次"
	}
	seen := map[string]bool{}
	for _, t := range order {
		if !slices.Contains(nodeTransports, t) {
			return "通道只能是 grpc、websocket、https"
		}
		if seen[t] {
			return "同一条通道不能出现两次"
		}
		seen[t] = true
	}
	return ""
}
