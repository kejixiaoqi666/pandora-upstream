package service

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// retireNodeForTest 把节点转成已退役（后台的退役接口 C2 删了，存量和删服务器时还会有已退役的节点）：
// 与删节点里转 retired 那一步同口径，撤链路、推名单与配置纪元。
func (s *Service) retireNodeForTest(ctx context.Context, id uuid.UUID, rowVersion int64, _ string) (AdminNode, error) {
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		n, err := s.nodeLockForWrite(ctx, id, rowVersion)
		if err != nil {
			return err
		}
		if n.ServingStatus == NodeRetired || !CanNodeTransition(n.ServingStatus, NodeRetired) {
			return inventoryConflict("节点已经退役")
		}
		ok, err := s.repo.SetNodeServing(ctx, id, n.ServingStatus, rowVersion, NodeRetired)
		if err != nil {
			return nodeWriteErr(err, nodeInt(n.ServerPort), nodeStr(n.ListenL4))
		}
		if !ok {
			return nodeVersionConflict(n.RowVersion)
		}
		s.nodeChanged(ctx, realtime.OpUpdate, id)
		if err := s.releaseChainLinksOfLanding(ctx, id); err != nil {
			return err
		}
		s.MarkUsersChanged(ctx)
		s.MarkConfigChanged(ctx)
		return nil
	})
	if err != nil {
		return AdminNode{}, err
	}
	return s.GetAdminNode(ctx, id)
}
