package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// UpsertCanaryBinding 插入或更新一条唯一诱饵绑定记录。
func (r *Repo) UpsertCanaryBinding(ctx context.Context, row model.CanaryBindingRow) error {
	return r.d.Conn(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "binding_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"watch_group_id", "status", "first_delivered_at", "last_delivered_at",
			"delivered_pulls", "self_check_hits", "hostile_hits", "last_hostile_at",
			"decided_at", "decision_reason", "retired", "rollback_by", "rollback_reason", "rolled_back_at",
		}),
	}).Create(&row).Error
}

// ListCanaryBindings 分页查询唯一诱饵绑定，status 为空时查全部，按分配时间倒序。
func (r *Repo) ListCanaryBindings(ctx context.Context, status string, limit, offset int) ([]model.CanaryBindingRow, int64, error) {
	q := r.d.Conn(ctx).Model(&model.CanaryBindingRow{})
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var rows []model.CanaryBindingRow
	err := q.Order("assigned_at DESC, binding_id DESC").Limit(limit).Offset(offset).Find(&rows).Error
	return rows, total, err
}

// ListCanaryBindingsByUsers 批量读取一批账号名下的唯一诱饵绑定，新的在前。
func (r *Repo) ListCanaryBindingsByUsers(ctx context.Context, userIDs []uuid.UUID) ([]model.CanaryBindingRow, error) {
	if len(userIDs) == 0 {
		return nil, nil
	}
	var rows []model.CanaryBindingRow
	err := r.d.Conn(ctx).Where("user_id IN ?", userIDs).Order("assigned_at DESC, binding_id DESC").Find(&rows).Error
	return rows, err
}

// GetCanaryBinding 按 binding_id 读取单条唯一诱饵绑定（在事务内调用时自动加行级排他锁）；不存在返回 nil。
func (r *Repo) GetCanaryBinding(ctx context.Context, bindingID string) (*model.CanaryBindingRow, error) {
	var row model.CanaryBindingRow
	err := r.d.Conn(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("binding_id = ?", bindingID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

// ActiveCanaryOfSub 查询某份订阅当前仍在观察中（retired = false AND status = 'observing'）的唯一诱饵；无则返回 nil。
func (r *Repo) ActiveCanaryOfSub(ctx context.Context, subID uuid.UUID) (*model.CanaryBindingRow, error) {
	var row model.CanaryBindingRow
	err := r.d.Conn(ctx).Where("subscription_id = ? AND retired = false AND status = 'observing'", subID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &row, err
}

// NextCanaryEpoch 返回某份订阅下一次签发唯一诱饵应使用的单调递增 epoch（首次为 0）。
func (r *Repo) NextCanaryEpoch(ctx context.Context, subID uuid.UUID) (int, error) {
	var row struct {
		Next int `gorm:"column:next"`
	}
	err := r.d.Conn(ctx).Raw(
		`SELECT COALESCE(MAX(epoch) + 1, 0) AS next FROM guard_canary_bindings WHERE subscription_id = ?`, subID,
	).Scan(&row).Error
	return row.Next, err
}

// RollbackCanaryBinding 将唯一诱饵置为已回滚（status='rolled_back', retired=true）并记录回滚人与原因。
func (r *Repo) RollbackCanaryBinding(ctx context.Context, bindingID, operatorID, reason, decisionReason string, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Model(&model.CanaryBindingRow{}).
		Where("binding_id = ? AND status <> 'rolled_back'", bindingID).
		Updates(map[string]any{
			"status":          "rolled_back",
			"retired":         true,
			"decided_at":      at,
			"decision_reason": decisionReason,
			"rollback_by":     operatorID,
			"rollback_reason": reason,
			"rolled_back_at":  at,
		})
	return res.RowsAffected == 1, res.Error
}
