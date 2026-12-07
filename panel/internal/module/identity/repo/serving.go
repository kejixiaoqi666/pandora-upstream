package repo

import (
	"context"

	"github.com/google/uuid"
)

// servingChunk 是一条 uuid[] 数组查询最多带的 id 数，避免单条 SQL 文本或响应体过大。
const servingChunk = 50000

// ActiveUserGroupRow 是一个 active 账号与它所在的用户组（nil = 默认组）。
type ActiveUserGroupRow struct {
	ID          uuid.UUID  `gorm:"column:id"`
	UserGroupID *uuid.UUID `gorm:"column:user_group_id"`
}

// ActiveUserGroups 批量取这些用户里 status = 'active' 的账号与用户组；单参数 uuid[] 查询替代超大 IN 占位符列表，降低绑定与往返开销。
func (r *Repo) ActiveUserGroups(ctx context.Context, ids []uuid.UUID) ([]ActiveUserGroupRow, error) {
	if len(ids) == 0 {
		return []ActiveUserGroupRow{}, nil
	}
	out := make([]ActiveUserGroupRow, 0, len(ids))
	for start := 0; start < len(ids); start += servingChunk {
		end := min(start+servingChunk, len(ids))
		var rows []ActiveUserGroupRow
		err := r.d.Conn(ctx).Raw(
			"SELECT id, user_group_id FROM users WHERE id = ANY(CAST(? AS uuid[])) AND status = 'active'",
			uuidArray(ids[start:end]),
		).Scan(&rows).Error
		if err != nil {
			return nil, mapErr(err)
		}
		out = append(out, rows...)
	}
	return out, nil
}
