package repo

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// InsertCoUseDisconnect 写入一条家庭合用超额短时断连租约。
func (r *Repo) InsertCoUseDisconnect(ctx context.Context, row *model.CoUseDisconnectRow) error {
	return r.d.Conn(ctx).Create(row).Error
}

// ActiveCoUseDisconnects 读取全部尚未恢复（restored_at IS NULL）的短时断连租约（包含已到点待恢复与未到点生效中）。
func (r *Repo) ActiveCoUseDisconnects(ctx context.Context) ([]model.CoUseDisconnectRow, error) {
	var rows []model.CoUseDisconnectRow
	err := r.d.Conn(ctx).
		Where("restored_at IS NULL").
		Order("disconnected_at ASC, id ASC").
		Find(&rows).Error
	return rows, err
}

// RestoreCoUseDisconnect 将单条未恢复的断连租约标记为已恢复。
func (r *Repo) RestoreCoUseDisconnect(ctx context.Context, id uuid.UUID, at time.Time, reason string) (bool, error) {
	res := r.d.Conn(ctx).Model(&model.CoUseDisconnectRow{}).
		Where("id = ? AND restored_at IS NULL", id).
		Updates(map[string]any{
			"restored_at":    at,
			"restore_reason": reason,
		})
	return res.RowsAffected == 1, res.Error
}

// ListCoUseDisconnects 分页列出家庭合用短时断连记录；activeOnly 为真时只列尚未恢复的活跃租约。
func (r *Repo) ListCoUseDisconnects(ctx context.Context, activeOnly bool, limit, offset int) ([]model.CoUseDisconnectRow, int64, error) {
	q := r.d.Conn(ctx).Model(&model.CoUseDisconnectRow{})
	if activeOnly {
		q = q.Where("restored_at IS NULL")
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []model.CoUseDisconnectRow
	err := q.Order("disconnected_at DESC, id DESC").Limit(limit).Offset(offset).Find(&rows).Error
	return rows, total, err
}
