package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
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
