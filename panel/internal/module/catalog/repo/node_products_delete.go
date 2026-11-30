package repo

// 删节点时的商品处理（C2）：列出这个节点的商品、一次下架在售的。

import (
	"context"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/catalog/model"
)

// NodeProductsOfNode 是这个节点的全部商品（含已下架的），在售在前。永不为 nil。
func (r *Repo) NodeProductsOfNode(ctx context.Context, nodeID uuid.UUID) ([]model.NodeProduct, error) {
	var out []model.NodeProduct
	if err := r.d.Conn(ctx).Raw(
		`SELECT * FROM node_products WHERE node_id = ? ORDER BY (status = 'active') DESC, sort_order, id`, nodeID).Scan(&out).Error; err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.NodeProduct{}
	}
	return out, nil
}

// ArchiveNodeProductsOfNode 把这个节点在售的商品全部下架（row_version 加一），返回下架了的商品。
func (r *Repo) ArchiveNodeProductsOfNode(ctx context.Context, nodeID uuid.UUID) ([]model.NodeProduct, error) {
	var out []model.NodeProduct
	err := r.d.Conn(ctx).Raw(`
		UPDATE node_products SET status = 'archived', row_version = row_version + 1, updated_at = now()
		 WHERE node_id = ? AND status = 'active'
		RETURNING *`, nodeID).Scan(&out).Error
	return out, err
}
