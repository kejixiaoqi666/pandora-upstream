package repo

// 在线上报里属于节点的部分：核对节点归属这台服务器（在线来源本身在 usage 模块）。

import (
	"context"

	"github.com/google/uuid"
)

// ServerNodeIDs 取给定节点里属于这台服务器的那些（不看删除与在役状态，名单另判）。
func (r *Repo) ServerNodeIDs(ctx context.Context, serverID uuid.UUID, nodeIDs []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := make(map[uuid.UUID]bool, len(nodeIDs))
	if len(nodeIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		ID uuid.UUID `gorm:"column:id"`
	}
	err := r.d.Conn(ctx).Raw(`SELECT id FROM nodes WHERE server_id = ? AND id IN ?`, serverID, nodeIDs).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = true
	}
	return out, nil
}
