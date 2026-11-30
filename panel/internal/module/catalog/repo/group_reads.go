package repo

import (
	"context"

	"github.com/google/uuid"
)

// GroupRefCountRow 是一个用户组被套餐可见名单引用的个数。
type GroupRefCountRow struct {
	UserGroupID uuid.UUID `gorm:"column:user_group_id"`
	Plans       int64     `gorm:"column:plans"`
}

// GroupRefCounts 统计各用户组被套餐的 plan_visible_groups 引用的次数。
func (r *Repo) GroupRefCounts(ctx context.Context) ([]GroupRefCountRow, error) {
	var rows []GroupRefCountRow
	if err := r.d.Conn(ctx).Raw(
		`SELECT pvg.user_group_id, count(*)::bigint AS plans FROM plan_visible_groups pvg
 GROUP BY pvg.user_group_id`,
	).Scan(&rows).Error; err != nil {
		return nil, mapErr(err)
	}
	if rows == nil {
		return []GroupRefCountRow{}, nil
	}
	return rows, nil
}
