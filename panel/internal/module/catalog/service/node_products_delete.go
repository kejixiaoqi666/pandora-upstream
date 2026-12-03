package service

// 删节点时的商品处理（C2，规划第 5 节「有人单独买了它」）：node 的删除预检列出这个节点的商品，
// 删除事务里把在售的一次下架；order 按商品 id 找这个节点的购买单算授权退款。

import (
	"context"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
)

// NodeProductRef 是一个节点商品的名称与是否在售。
type NodeProductRef struct {
	ID     uuid.UUID
	Name   string
	Active bool
}

// NodeProductsOfNode 是这个节点的全部商品（含已下架的），在售在前。永不为 nil。
func (s *Service) NodeProductsOfNode(ctx context.Context, nodeID uuid.UUID) ([]NodeProductRef, error) {
	rows, err := s.repo.NodeProductsOfNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	out := make([]NodeProductRef, 0, len(rows))
	for _, p := range rows {
		out = append(out, NodeProductRef{ID: p.ID, Name: p.Name, Active: p.Status == NodeProductActive})
	}
	return out, nil
}

// ArchiveNodeProductsOfNode 在调用方（删节点）的事务里把这个节点在售的商品全部下架，每个写一条 node.product_archive 审计；
// 返回下架了几个。之后才到账的购买单按「商品已下架」关单、钱转余额（archived.go 的既有口径）。
func (s *Service) ArchiveNodeProductsOfNode(ctx context.Context, nodeID uuid.UUID) (int, error) {
	var n int
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		rows, err := s.repo.ArchiveNodeProductsOfNode(ctx, nodeID)
		if err != nil {
			return err
		}
		for _, p := range rows {
			id := p.ID
			if err := s.audit.Write(ctx, auditsvc.Event{
				Action: "node.product_archive", ResourceType: "node_product", ResourceID: &id,
				Data: map[string]any{"name": p.Name, "reason": "node_deleted"},
			}); err != nil {
				return err
			}
		}
		n = len(rows)
		return nil
	})
	return n, err
}
