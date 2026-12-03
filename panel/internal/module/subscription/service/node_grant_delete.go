package service

// 删节点时的授权处理（C2，规划第 5 节「删除节点时的节点授权退款」）：order 先按没加锁读出的授权算退款、记账，
// 再在同一事务里一并收回，并核对收回的正是算过的那些（期间有人续费或新买就整笔回滚，让管理员重看预检）。
// 不先锁授权：节点购买的结算是「平台收入科目 → 订阅 → 授权」，删节点若先锁授权再记账会与它反序互等。

import (
	"context"
	"time"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
)

// NodeGrantsOnNode 是这个节点上还没收回的授权（含到期但周期任务还没翻状态的），按 id 升序，不加锁。
// 视图里不带节点名与邮箱；Effective 按此刻算。永不为 nil。
func (s *Service) NodeGrantsOnNode(ctx context.Context, nodeID uuid.UUID) ([]NodeGrant, error) {
	rows, err := s.repo.NodeGrantsActiveOnNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]NodeGrant, 0, len(rows))
	for _, g := range rows {
		out = append(out, nodeGrantView(g, "", nil, now))
	}
	return out, nil
}

// NodeGrantPriorEnds 是每个用户在这个节点上已结束的授权最晚的结束时刻（收回取收回时刻、到期取到期时刻）。
// 删节点算退款时，只有不早于它履约的购买单属于现在这条有效授权。
func (s *Service) NodeGrantPriorEnds(ctx context.Context, nodeID uuid.UUID) (map[uuid.UUID]time.Time, error) {
	return s.repo.NodeGrantPriorEnds(ctx, nodeID)
}

// RevokeNodeGrantsOnNode 在调用方（删节点）的事务里把这个节点上没收回的授权全部收回，每条写一条 node.grant_revoke 审计
// （reason = node_deleted），提交后推名单纪元。返回收回了的授权（收回前的到期时间与订单），供调用方核对。
func (s *Service) RevokeNodeGrantsOnNode(ctx context.Context, nodeID uuid.UUID, nodeName string) ([]NodeGrant, error) {
	gn, err := s.grantNodesPort()
	if err != nil {
		return nil, err
	}
	var out []NodeGrant
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		now := s.now()
		rows, err := s.repo.RevokeNodeGrantsOnNode(ctx, nodeID, now)
		if err != nil {
			return err
		}
		out = make([]NodeGrant, 0, len(rows))
		for i := range rows {
			data := nodeGrantAuditData(&rows[i], nodeName)
			data["reason"] = "node_deleted"
			if err := s.audit.Write(ctx, auditsvc.Event{
				Action: "node.grant_revoke", ResourceType: "user", ResourceID: &rows[i].UserID, Data: data,
			}); err != nil {
				return err
			}
			out = append(out, nodeGrantView(rows[i], nodeName, nil, now))
		}
		if len(rows) > 0 {
			gn.MarkUsersChanged(ctx)
		}
		return nil
	})
	return out, err
}
