package service

// 独立节点商品（表属 catalog，2026-11-12 迁过去）要的节点事实：node 实现 catalog 的 SaleNodes 端口。

import (
	"context"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
)

var _ catalogsvc.SaleNodes = (*Service)(nil)

// SaleNodeFacts 批量取节点的展示名、是否已退役或已删除、独立售卖开关（一条 SQL，含已删除的节点）。
func (s *Service) SaleNodeFacts(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]catalogsvc.SaleNode, error) {
	rows, err := s.repo.SaleNodeFacts(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]catalogsvc.SaleNode, len(rows))
	for _, r := range rows {
		out[r.ID] = catalogsvc.SaleNode{Name: r.Name, Gone: r.RetiredAt != nil || r.DeletedAt != nil, AllowSale: r.AllowStandaloneSale}
	}
	return out, nil
}

// LockSaleNode 锁住一个没删除的节点行（FOR UPDATE）并取事实：上架商品与改售卖开关、退役互斥。不存在或已删除回 false。
func (s *Service) LockSaleNode(ctx context.Context, id uuid.UUID) (catalogsvc.SaleNode, bool, error) {
	n, ok, err := s.repo.NodeByID(ctx, id, true)
	if err != nil || !ok {
		return catalogsvc.SaleNode{}, false, err
	}
	return catalogsvc.SaleNode{Name: displayOrName(n), Gone: n.RetiredAt != nil, AllowSale: n.AllowStandaloneSale}, true, nil
}
