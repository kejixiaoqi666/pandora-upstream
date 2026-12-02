package service

// 独立节点授权（node_grants）2026-11-12 迁到 subscription（表属那边）。这里只剩两件事：
// 一是给 subscription 提供授权要用的节点事实与名单纪元（实现它的 GrantNodes 端口）；
// 二是名单与订阅线路经 NodeGrants 端口读有效授权（实现在 subscription）。

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
)

// NodeGrants 是名单与订阅线路要读的有效授权；*subsvc.Service 满足。
type NodeGrants interface {
	// ActiveGrantNodeIDs 是绑在这一份订阅上、此刻有效的授权的节点 id。永不为 nil。
	ActiveGrantNodeIDs(ctx context.Context, subscriptionID uuid.UUID, now time.Time) ([]uuid.UUID, error)
	// ActiveGrantsByNodes 是这些节点此刻有效、已绑订阅的授权：节点 id → 订阅 id（按订阅 id 升序）。
	ActiveGrantsByNodes(ctx context.Context, nodeIDs []uuid.UUID, now time.Time) (map[uuid.UUID][]uuid.UUID, error)
}

// UseNodeGrants 只在启动装配时调用（不并发安全）。
func (s *Service) UseNodeGrants(g NodeGrants) { s.grants = g }

// activeGrantNodeIDs 没装配授权端口时当没有授权（只少并上独立节点，不多放行）；生产由 MissingPorts 保证装配。
func (s *Service) activeGrantNodeIDs(ctx context.Context, subscriptionID uuid.UUID) ([]uuid.UUID, error) {
	if s.grants == nil {
		return nil, nil
	}
	return s.grants.ActiveGrantNodeIDs(ctx, subscriptionID, s.now())
}

// activeGrantsByNodes 同上：没装配时当没有授权。
func (s *Service) activeGrantsByNodes(ctx context.Context, nodeIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error) {
	if s.grants == nil {
		return map[uuid.UUID][]uuid.UUID{}, nil
	}
	return s.grants.ActiveGrantsByNodes(ctx, nodeIDs, s.now())
}

// GrantNodeNames 是这些节点的展示名（展示名优先、没有用名称），含已删除的节点。subscription 的授权列表用。
func (s *Service) GrantNodeNames(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	return s.repo.NodeDisplayNames(ctx, ids)
}

// GrantNode 是一个没删除的节点的展示名；节点不存在或已删除回 false。subscription 新增授权与按节点列授权时用。
func (s *Service) GrantNode(ctx context.Context, id uuid.UUID) (string, bool, error) {
	n, ok, err := s.repo.NodeByID(ctx, id, false)
	if err != nil || !ok {
		return "", false, err
	}
	return displayOrName(n), true, nil
}

// BumpUsersEpoch 立即推进名单纪元，失败返回错误（授权到期的周期任务用）。
func (s *Service) BumpUsersEpoch(ctx context.Context) error {
	return s.bumpErr(ctx, UsersEpochKey, "users")
}

func displayOrName(n model.Node) string {
	if n.DisplayName != nil && *n.DisplayName != "" {
		return *n.DisplayName
	}
	return n.Name
}
