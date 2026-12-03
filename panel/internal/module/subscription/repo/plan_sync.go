package repo

// 套餐保存时勾「同时更新老用户」（catalog 的 SavePlan 经 SubscriptionSync 调）：锁住要切的订阅、批量改流量主行上限。

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
)

// PlanSyncSub 是要切到新版本的一份在用订阅（带流量覆盖，覆盖压过新版本）。
type PlanSyncSub struct {
	ID                       uuid.UUID `gorm:"column:id"`
	UserID                   uuid.UUID `gorm:"column:user_id"`
	PlanVersionID            uuid.UUID `gorm:"column:plan_version_id"`
	TrafficLimitOverride     *int64    `gorm:"column:traffic_limit_override"`
	TrafficUnlimitedOverride bool      `gorm:"column:traffic_unlimited_override"`
}

// LockPlanSyncSubs 按 id 顺序锁住套餐 planID 下还不在 target 版本上的在用订阅（先锁订阅、再锁配额，与其他写路径同序）。
func (r *Repo) LockPlanSyncSubs(ctx context.Context, planID, target uuid.UUID) ([]PlanSyncSub, error) {
	var out []PlanSyncSub
	err := r.d.Conn(ctx).Raw(`
		SELECT id, user_id, plan_version_id, traffic_limit_override, traffic_unlimited_override
		  FROM subscriptions
		 WHERE plan_id = ? AND status = 'active' AND plan_version_id <> ?
		 ORDER BY id
		   FOR NO KEY UPDATE`, planID, target).Scan(&out).Error
	return out, mapErr(err)
}

// QuotaLimit 是一条配额行的新上限；Limit 为 nil = 不限。
type QuotaLimit struct {
	ID    uuid.UUID
	Limit *int64
}

// SetQuotaLimits 批量改配额行上限（只动 limit_value，已用与本期送的量不动）。行须已在本事务里锁住。
func (r *Repo) SetQuotaLimits(ctx context.Context, rows []QuotaLimit, at time.Time) error {
	if len(rows) == 0 {
		return nil
	}
	var values strings.Builder
	args := make([]any, 0, 1+2*len(rows))
	args = append(args, at)
	for i, q := range rows {
		if i > 0 {
			values.WriteString(", ")
		}
		values.WriteString("(?::uuid, ?::bigint)")
		args = append(args, q.ID, q.Limit)
	}
	return mapErr(r.d.Conn(ctx).Exec(`
		UPDATE quota_balances AS q
		   SET limit_value = v.limit_value, updated_at = ?
		  FROM (VALUES `+values.String()+`) AS v(id, limit_value)
		 WHERE q.id = v.id`, args...).Error)
}
