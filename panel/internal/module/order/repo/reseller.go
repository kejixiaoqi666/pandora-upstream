package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// LockResellerOpens 在当前事务里拿本人的分销开通咨询锁：同一个分销商的批量开通排队，每日上限才数得准。
// 只有分销开通拿它，与用户端建单的 order:purchases 锁不交叉。
func (r *Repo) LockResellerOpens(ctx context.Context, userID uuid.UUID) error {
	return mapErr(r.d.Conn(ctx).Exec(
		"SELECT pg_advisory_xact_lock(hashtextextended(?, 0))",
		"order:reseller_opens:"+userID.String(),
	).Error)
}

// ResellerOpenedSince 数本人从 since 起建的分销新购单（各种状态都算：分销单当场履约，失败的整批回滚、不留单）。
// 走 orders_reseller_user_created_idx。
func (r *Repo) ResellerOpenedSince(ctx context.Context, userID uuid.UUID, since time.Time) (int, error) {
	var n int
	err := r.d.Conn(ctx).Raw(
		`SELECT count(*) FROM orders WHERE user_id = ? AND channel = 'reseller' AND kind = 'new' AND created_at >= ?`,
		userID, since,
	).Scan(&n).Error
	return n, mapErr(err)
}

// ResellerDay 是分销商某一天（站点时区）的开通、续费份数与花费、销毁退回的余额。
type ResellerDay struct {
	Day      time.Time       `gorm:"column:day"`
	Opened   int             `gorm:"column:opened"`
	Renewed  int             `gorm:"column:renewed"`
	Spent    decimal.Decimal `gorm:"column:spent"`
	Refunded decimal.Decimal `gorm:"column:refunded"`
	// Destroyed 是这天销毁的份数（按吊销凭据的时刻算）
	Destroyed int `gorm:"column:destroyed"`
}

// ResellerDaily 按站点时区 tz 的自然日汇总本人从 since 起的分销单（已付、已履约）与分销销毁退款；只出有数的日子，按日期升序。
// 分销单走 orders_reseller_user_created_idx；退款走 ledger_entries_account_idx（本人余额科目）；销毁份数走 subscriptions_reseller_user_idx。
func (r *Repo) ResellerDaily(ctx context.Context, userID uuid.UUID, since time.Time, tz string) ([]ResellerDay, error) {
	out := []ResellerDay{}
	err := r.d.Conn(ctx).Raw(`
		WITH o AS (
		  SELECT (created_at AT TIME ZONE ?)::date AS day,
		         count(*) FILTER (WHERE kind = 'new') AS opened,
		         count(*) FILTER (WHERE kind = 'renewal') AS renewed,
		         sum(total_amount) AS spent
		    FROM orders
		   WHERE user_id = ? AND channel = 'reseller' AND status IN ('paid', 'fulfilled') AND created_at >= ?
		   GROUP BY 1),
		f AS (
		  SELECT (e.created_at AT TIME ZONE ?)::date AS day, sum(e.amount) AS refunded
		    FROM ledger_accounts a
		    JOIN ledger_entries e ON e.account_id = a.id AND e.created_at >= ? AND e.direction = 'credit'
		    JOIN ledger_transactions t ON t.id = e.transaction_id AND t.kind = 'reseller_refund'
		   WHERE a.owner_user_id = ? AND a.account_type = 'user_balance'
		   GROUP BY 1),
		d AS (
		  SELECT (x.at AT TIME ZONE ?)::date AS day, count(*) AS destroyed
		    FROM (SELECT min(c.revoked_at) AS at
		            FROM subscriptions s
		            JOIN subscription_credentials c ON c.subscription_id = s.id AND c.revoked_reason = 'reseller_destroyed'
		           WHERE s.user_id = ? AND s.reseller
		           GROUP BY s.id) x
		   WHERE x.at >= ?
		   GROUP BY 1)
		SELECT coalesce(o.day, f.day, d.day)::timestamp AS day, coalesce(o.opened, 0) AS opened, coalesce(o.renewed, 0) AS renewed,
		       coalesce(o.spent, 0) AS spent, coalesce(f.refunded, 0) AS refunded, coalesce(d.destroyed, 0) AS destroyed
		  FROM o FULL JOIN f ON f.day = o.day
		  FULL JOIN d ON d.day = coalesce(o.day, f.day)
		 ORDER BY 1`, tz, userID, since, tz, since, userID, tz, userID, since).Scan(&out).Error
	return out, mapErr(err)
}
