package repo

import (
	"context"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/integrity"
)

// LivePlanRow 是一个套餐下的有效订阅：份数与最多 integrity.SampleLimit 个订阅 id（新的在前，逗号分隔）。
type LivePlanRow struct {
	PlanID uuid.UUID `gorm:"column:plan_id"`
	N      int64     `gorm:"column:n"`
	Sample string    `gorm:"column:sample"`
}

// LiveSubscriptionsByPlan 按套餐数 active 且没到期的订阅，跳过 excludeUsers（管理员：他们拿全部节点，不看套餐线路）。
// 走 subscriptions_active_end_idx 的范围扫描，按套餐聚合，行数是套餐数。
func (r *Repo) LiveSubscriptionsByPlan(ctx context.Context, now time.Time, excludeUsers []uuid.UUID) ([]LivePlanRow, error) {
	cond, args := "", []any{now}
	if len(excludeUsers) > 0 {
		cond = " AND user_id NOT IN ?"
		args = append(args, excludeUsers)
	}
	var out []LivePlanRow
	err := r.d.Conn(ctx).Raw(`
		SELECT plan_id, count(*) AS n,
		       array_to_string((array_agg(id::text ORDER BY id DESC))[1:`+strconv.Itoa(integrity.SampleLimit)+`], ',') AS sample
		  FROM subscriptions
		 WHERE status = 'active' AND current_period_end > ?`+cond+`
		 GROUP BY plan_id
		 ORDER BY plan_id`, args...).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// ExpireOverdueRows 找到期时间早于 before 仍是 active 的订阅（到期扫描该改 expired 而没改；待激活的期末是占位，不算）。
// 走 subscriptions_active_end_idx（current_period_end，WHERE status = 'active'）的范围扫描。样例是订阅 id。
func (r *Repo) ExpireOverdueRows(ctx context.Context, before time.Time) ([]integrity.Row, error) {
	var out []integrity.Row
	err := r.d.Conn(ctx).Raw(`
		SELECT id::text AS id, count(*) OVER () AS n
		  FROM subscriptions
		 WHERE status = 'active' AND current_period_end < ? AND NOT activation_pending
		 ORDER BY id DESC
		 LIMIT ?`, before, integrity.SampleLimit).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}

// CloseOverdueRows 找已过期、续费窗口没关、到期时间早于 before 的订阅（到期扫描该写 renewal_closed_at、吊销凭据而没做）。
// 走 subscriptions_expired_open_idx（current_period_end，WHERE status = 'expired' AND renewal_closed_at IS NULL）。样例是订阅 id。
func (r *Repo) CloseOverdueRows(ctx context.Context, before time.Time) ([]integrity.Row, error) {
	var out []integrity.Row
	err := r.d.Conn(ctx).Raw(`
		SELECT id::text AS id, count(*) OVER () AS n
		  FROM subscriptions
		 WHERE status = 'expired' AND renewal_closed_at IS NULL AND current_period_end < ?
		 ORDER BY id DESC
		 LIMIT ?`, before, integrity.SampleLimit).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}
