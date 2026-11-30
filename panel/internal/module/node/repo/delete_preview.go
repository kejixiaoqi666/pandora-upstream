package repo

import (
	"context"

	"github.com/google/uuid"
)

// EmptiedPool 是删掉某个节点后再没有在役节点的权限组。
type EmptiedPool struct {
	ID   uuid.UUID `gorm:"column:id"`
	Name string    `gorm:"column:name"`
}

// PoolsEmptiedBy 是删掉这个节点后会变空的权限组：节点自己在役、组里没有别的在役（未删除）节点。
// 节点不在役时删它不改变任何组的在役数，回空。一条 SQL，走 node_pool_members 的两个索引。
func (r *Repo) PoolsEmptiedBy(ctx context.Context, nodeID uuid.UUID) ([]EmptiedPool, error) {
	var out []EmptiedPool
	err := r.d.Conn(ctx).Raw(`
		SELECT p.id, p.name
		  FROM node_pool_members m
		  JOIN node_pools p ON p.id = m.pool_id
		  JOIN nodes self ON self.id = m.node_id
		 WHERE m.node_id = ? AND self.serving_status = 'active' AND self.deleted_at IS NULL
		   AND NOT EXISTS (
		       SELECT 1 FROM node_pool_members o JOIN nodes n ON n.id = o.node_id
		        WHERE o.pool_id = m.pool_id AND o.node_id <> m.node_id
		          AND n.serving_status = 'active' AND n.deleted_at IS NULL)
		 ORDER BY p.name, p.id`, nodeID).Scan(&out).Error
	if out == nil {
		out = []EmptiedPool{}
	}
	return out, inventoryErr(err)
}

// BrokenChain 是删掉某个节点后会断的链式组：Role 是 entry（节点是组的入口，整组断）或 landing（节点是某个成员的落地，这一条断）。
type BrokenChain struct {
	GroupID uuid.UUID `gorm:"column:group_id"`
	Name    string    `gorm:"column:name"`
	Role    string    `gorm:"column:role"`
}

// ChainsBrokenBy 是这个节点做入口或落地的链式组（一条 SQL，走 chain_groups_entry_key 与 chain_members_landing_idx）。
func (r *Repo) ChainsBrokenBy(ctx context.Context, nodeID uuid.UUID) ([]BrokenChain, error) {
	var out []BrokenChain
	err := r.d.Conn(ctx).Raw(`
		SELECT g.id AS group_id, g.name, 'entry' AS role FROM chain_groups g WHERE g.entry_node_id = @id
		UNION ALL
		SELECT g.id, g.name, 'landing' FROM chain_members m JOIN chain_groups g ON g.id = m.group_id
		 WHERE m.landing_node_id = @id AND g.entry_node_id <> @id
		 ORDER BY 2, 1`, map[string]any{"id": nodeID}).Scan(&out).Error
	if out == nil {
		out = []BrokenChain{}
	}
	return out, inventoryErr(err)
}

// ServerNodeRow 是服务器名下一个没删除的节点：名称、协议与服务状态（删服务器预检用）。
type ServerNodeRow struct {
	ID            uuid.UUID `gorm:"column:id"`
	Name          string    `gorm:"column:name"`
	NodeType      *string   `gorm:"column:node_type"`
	ServingStatus string    `gorm:"column:serving_status"`
}

// ServerLiveNodes 列出服务器名下没删除、没退役的节点，按名称排（一条 SQL）。
func (r *Repo) ServerLiveNodes(ctx context.Context, serverID uuid.UUID) ([]ServerNodeRow, error) {
	var out []ServerNodeRow
	err := r.d.Conn(ctx).Raw(`
		SELECT id, name, node_type, serving_status FROM nodes
		 WHERE server_id = ? AND deleted_at IS NULL AND serving_status IN ('draft', 'active', 'disabled')
		 ORDER BY name, id`, serverID).Scan(&out).Error
	if out == nil {
		out = []ServerNodeRow{}
	}
	return out, inventoryErr(err)
}
