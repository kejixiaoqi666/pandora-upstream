package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// RefereeRow 是某人名下一位被邀请人（生效视图）：账号信息加绑定邀请关系的时间。
type RefereeRow struct {
	ID          uuid.UUID `gorm:"column:id"`
	Email       string    `gorm:"column:email"`
	DisplayName *string   `gorm:"column:display_name"`
	Status      string    `gorm:"column:status"`
	CreatedAt   time.Time `gorm:"column:created_at"`
	BoundAt     time.Time `gorm:"column:bound_at"`
}

// InviteesOf 取某人邀请的人（生效视图，后台改过邀请人的以最新一条为准）的一页和总数，绑定时间新的在前。
func (r *Repo) InviteesOf(ctx context.Context, referrerID uuid.UUID, limit, offset int) ([]RefereeRow, int64, error) {
	var total int64
	if err := r.d.Conn(ctx).Raw("SELECT count(*) FROM effective_referrals WHERE referrer_user_id = ?", referrerID).Scan(&total).Error; err != nil {
		return nil, 0, err
	}
	rows := []RefereeRow{}
	err := r.d.Conn(ctx).Raw(
		`SELECT u.id, u.email::text AS email, u.display_name, u.status, u.created_at, coalesce(r.bound_at, u.created_at) AS bound_at
		   FROM effective_referrals r JOIN users u ON u.id = r.referee_user_id
		  WHERE r.referrer_user_id = ?
		  ORDER BY coalesce(r.bound_at, u.created_at) DESC, u.id DESC
		  LIMIT ? OFFSET ?`,
		referrerID, limit, offset,
	).Scan(&rows).Error
	return rows, total, err
}
