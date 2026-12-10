package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/aegispanel/aegis/internal/module/security/model"
)

// coUseLockKey 是家庭合用短时断连巡检的跨进程互斥咨询锁名（serve 关开关时的立即恢复与 worker 每分钟巡检共用）。
const coUseLockKey = "guard:couse_enforce"

// WithCoUseLock 持有跨进程互斥锁执行 fn：别的实例正在巡检时阻塞等待（受语句超时约束）。
//
// 与 webhook 的 WithDispatchLock 同一写法：锁跟着一个只持有它的事务走，fn 结束后提交即释放，
// 进程崩溃或 ctx 取消时随事务结束，不会泄漏；fn 拿到的是原 ctx，里面的读写照常走连接池、各自提交。
func (r *Repo) WithCoUseLock(ctx context.Context, fn func(ctx context.Context) error) error {
	return r.d.Conn(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?, 0))", coUseLockKey).Error; err != nil {
			return err
		}
		return fn(ctx)
	})
}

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
