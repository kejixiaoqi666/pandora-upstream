package service

// 独立节点授权（node_grants）2026-11-12 迁到 subscription（表属那边）。这里只剩两件事：
// 一是给 subscription 提供授权要用的节点事实与名单纪元（实现它的 GrantNodes 端口）；
// 二是名单与订阅线路经 NodeGrants 端口读有效授权（实现在 subscription）。

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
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

// PlanPoolAdmits 实现 subscription 的 GrantNodes 端口：逐问回答节点在不在这份订阅的套餐池里，与名单按池放行（poolRosters）
// 同一套判断：账号是 active（ActiveUserGroups 里有它）；管理员的订阅进节点所在的每一个池（节点至少在一个池里）；
// 其余要节点所在的池里有套餐（按版本找到）绑的池、且这个池的用户组限定放行账号的组（poolAdmits）。
// 订阅本身在不在服务、strict 设备超限由调用方另判。只读，固定 5 次读（与问几个无关），不加行锁；扣量的事务里调。
func (s *Service) PlanPoolAdmits(ctx context.Context, qs []subsvc.PlanPoolQuery) ([]bool, error) {
	out := make([]bool, len(qs))
	if len(qs) == 0 {
		return out, nil
	}
	if s.users == nil || s.versions == nil || s.catalog == nil {
		return nil, errDeliveryPortMissing
	}
	nodeIDs := make([]uuid.UUID, 0, len(qs))
	userIDs := make([]uuid.UUID, 0, len(qs))
	versionIDs := make([]uuid.UUID, 0, len(qs))
	for _, q := range qs {
		nodeIDs = append(nodeIDs, q.NodeID)
		userIDs = append(userIDs, q.UserID)
		versionIDs = append(versionIDs, q.PlanVersionID)
	}
	nodePools, err := s.repo.NodePoolIDs(ctx, uniqueUUIDs(nodeIDs))
	if err != nil {
		return nil, err
	}
	var pools []uuid.UUID
	for _, ps := range nodePools {
		pools = append(pools, ps...)
	}
	poolGroups, err := s.repo.PoolUserGroupIDs(ctx, uniqueUUIDs(pools))
	if err != nil {
		return nil, err
	}
	groups, err := s.users.ActiveUserGroups(ctx, uniqueUUIDs(userIDs))
	if err != nil {
		return nil, err
	}
	versions, err := s.versions.VersionsByIDs(ctx, uniqueUUIDs(versionIDs))
	if err != nil {
		return nil, err
	}
	planIDs := make([]uuid.UUID, 0, len(versions))
	for _, v := range versions {
		planIDs = append(planIDs, v.PlanID)
	}
	planPools, err := s.catalog.PlanPools(ctx, uniqueUUIDs(planIDs))
	if err != nil {
		return nil, err
	}
	for i, q := range qs {
		inPools := nodePools[q.NodeID]
		group, active := groups[q.UserID]
		if len(inPools) == 0 || !active {
			continue
		}
		if q.Admin {
			out[i] = true
			continue
		}
		v, ok := versions[q.PlanVersionID]
		if !ok {
			continue
		}
		for _, p := range planPools[v.PlanID] {
			if slices.Contains(inPools, p) && poolAdmits(poolGroups[p], group) {
				out[i] = true
				break
			}
		}
	}
	return out, nil
}
