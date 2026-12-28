package service

// 节点的批量校验与排序。

import (
	"context"
	"fmt"
	"slices"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// nodeReorderMax 是一次排序最多的节点数。
const nodeReorderMax = 200

// nodeBatchRefs 校验节点引用，返回统一锁序的 id 和每个节点的预期版本。
func nodeBatchRefs(items []NodeVersionRef, limit int) ([]uuid.UUID, map[uuid.UUID]int64, error) {
	invalid := func() error {
		return inventoryInvalid("items", fmt.Sprintf("必须包含 1 到 %d 个节点，ID 不重复且带 row_version", limit))
	}
	if len(items) == 0 || len(items) > limit {
		return nil, nil, invalid()
	}
	ids := make([]uuid.UUID, len(items))
	versions := make(map[uuid.UUID]int64, len(items))
	for i, it := range items {
		if _, seen := versions[it.ID]; seen || it.RowVersion <= 0 {
			return nil, nil, invalid()
		}
		ids[i] = it.ID
		versions[it.ID] = it.RowVersion
	}
	slices.SortFunc(ids, compareUUID)
	return ids, versions, nil
}

// lockBatchNodes 锁住整批节点；有任意节点不存在就拒绝整批操作。
func (s *Service) lockBatchNodes(ctx context.Context, ids []uuid.UUID) ([]model.Node, error) {
	rows, err := s.repo.NodesByIDsForUpdate(ctx, ids)
	if err != nil {
		return nil, err
	}
	if len(rows) != len(ids) {
		return nil, errs.New(errs.NotFound)
	}
	return rows, nil
}

// ReorderNodes 批量改排序键：先全部核对版本，再逐个写；整批原子。
func (s *Service) ReorderNodes(ctx context.Context, items []NodeOrderItem) error {
	refs := make([]NodeVersionRef, len(items))
	orders := make(map[uuid.UUID]int, len(items))
	for i, it := range items {
		refs[i] = NodeVersionRef{ID: it.ID, RowVersion: it.RowVersion}
		orders[it.ID] = it.SortOrder
	}
	sorted, want, err := nodeBatchRefs(refs, nodeReorderMax)
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		rows, err := s.lockBatchNodes(ctx, sorted)
		if err != nil {
			return err
		}
		for _, n := range rows {
			if n.RowVersion != want[n.ID] {
				return nodeVersionConflict(n.RowVersion)
			}
		}
		for _, n := range rows {
			ok, err := s.repo.SetNodeSortOrder(ctx, n.ID, n.RowVersion, orders[n.ID])
			if err != nil {
				return err
			}
			if !ok {
				return nodeVersionConflict(n.RowVersion)
			}
			s.nodeChanged(ctx, realtime.OpUpdate, n.ID)
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: "node.order_batch", ResourceType: "node_set",
			Data: map[string]any{"count": len(rows)}})
	})
}
