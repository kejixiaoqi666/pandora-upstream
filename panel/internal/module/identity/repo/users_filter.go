package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// IdentityCond 是后台用户列表里只靠 identity 自己的表就能判的条件（users 与生效邀请关系视图）；零值不筛。
// 时间区间都是半开区间：From 含、To 不含。
type IdentityCond struct {
	EmailVerified   *bool      // true 已验证邮箱，false 未验证
	EmailDomain     string     // 非空：邮箱 @ 后面的域名等于它（调用方已转小写）
	CreatedFrom     *time.Time // 注册时间
	CreatedTo       *time.Time
	LastLoginFrom   *time.Time // 最近登录时间
	LastLoginTo     *time.Time
	NeverLoggedIn   *bool      // true 从没登录过，false 登录过
	HasReferrer     *bool      // 生效邀请关系里有没有上级
	ReferrerPattern string     // 非空：上级的邮箱 ILIKE 它（已转义）
	ReferrerExactID *uuid.UUID // 非空：与 ReferrerPattern 二者命中其一
	InviteesMin     int        // >0：名下（生效邀请关系）邀请人数不少于它
	HasNote         *bool      // 有无后台备注（只有空白算没有）
	NotePattern     string     // 非空：后台备注 ILIKE 它（已转义）
}

func applyIdentityWhere(tx *gorm.DB, c IdentityCond) *gorm.DB {
	if c.EmailVerified != nil {
		if *c.EmailVerified {
			tx = tx.Where("u.email_verified_at IS NOT NULL")
		} else {
			tx = tx.Where("u.email_verified_at IS NULL")
		}
	}
	if c.EmailDomain != "" {
		tx = tx.Where("lower(split_part(u.email::text, '@', 2)) = ?", c.EmailDomain)
	}
	if c.CreatedFrom != nil {
		tx = tx.Where("u.created_at >= ?", *c.CreatedFrom)
	}
	if c.CreatedTo != nil {
		tx = tx.Where("u.created_at < ?", *c.CreatedTo)
	}
	if c.LastLoginFrom != nil {
		tx = tx.Where("u.last_login_at >= ?", *c.LastLoginFrom)
	}
	if c.LastLoginTo != nil {
		tx = tx.Where("u.last_login_at < ?", *c.LastLoginTo)
	}
	if c.NeverLoggedIn != nil {
		if *c.NeverLoggedIn {
			tx = tx.Where("u.last_login_at IS NULL")
		} else {
			tx = tx.Where("u.last_login_at IS NOT NULL")
		}
	}
	if c.HasReferrer != nil {
		if *c.HasReferrer {
			tx = tx.Where("EXISTS (SELECT 1 FROM effective_referrals r WHERE r.referee_user_id = u.id)")
		} else {
			tx = tx.Where("NOT EXISTS (SELECT 1 FROM effective_referrals r WHERE r.referee_user_id = u.id)")
		}
	}
	if c.ReferrerPattern != "" {
		cond := "ru.email::text ILIKE ? ESCAPE '\\'"
		args := []any{c.ReferrerPattern}
		if c.ReferrerExactID != nil {
			cond = "(" + cond + " OR ru.id = ?)"
			args = append(args, *c.ReferrerExactID)
		}
		tx = tx.Where("EXISTS (SELECT 1 FROM effective_referrals r JOIN users ru ON ru.id = r.referrer_user_id WHERE r.referee_user_id = u.id AND "+cond+")", args...)
	}
	if c.InviteesMin > 0 {
		tx = tx.Where("u.id IN (SELECT referrer_user_id FROM effective_referrals GROUP BY referrer_user_id HAVING count(*) >= ?)", c.InviteesMin)
	}
	if c.HasNote != nil {
		if *c.HasNote {
			tx = tx.Where("btrim(coalesce(u.admin_note, '')) <> ''")
		} else {
			tx = tx.Where("btrim(coalesce(u.admin_note, '')) = ''")
		}
	}
	if c.NotePattern != "" {
		tx = tx.Where("coalesce(u.admin_note, '') ILIKE ? ESCAPE '\\'", c.NotePattern)
	}
	return tx
}

// ReferrersOf 批量取一批被邀请人的上级（生效视图）；没有上级的不在结果里。一条 SQL，与行数无关。
func (r *Repo) ReferrersOf(ctx context.Context, refereeIDs []uuid.UUID) (map[uuid.UUID]UserRef, error) {
	out := make(map[uuid.UUID]UserRef, len(refereeIDs))
	if len(refereeIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		RefereeID uuid.UUID `gorm:"column:referee_user_id"`
		ID        uuid.UUID `gorm:"column:id"`
		Email     string    `gorm:"column:email"`
	}
	err := r.d.Conn(ctx).Raw(
		"SELECT r.referee_user_id, u.id, u.email::text AS email FROM effective_referrals r JOIN users u ON u.id = r.referrer_user_id WHERE r.referee_user_id = ANY(CAST(? AS uuid[]))",
		uuidArray(refereeIDs),
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.RefereeID] = UserRef{ID: row.ID, Email: row.Email}
	}
	return out, nil
}

// InviteeCounts 批量取一批用户各自邀请的人数（生效视图）；没邀请过的不在结果里。
func (r *Repo) InviteeCounts(ctx context.Context, referrerIDs []uuid.UUID) (map[uuid.UUID]int64, error) {
	out := make(map[uuid.UUID]int64, len(referrerIDs))
	if len(referrerIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		ReferrerID uuid.UUID `gorm:"column:referrer_user_id"`
		N          int64     `gorm:"column:n"`
	}
	err := r.d.Conn(ctx).Raw(
		"SELECT referrer_user_id, count(*) AS n FROM effective_referrals WHERE referrer_user_id = ANY(CAST(? AS uuid[])) GROUP BY referrer_user_id",
		uuidArray(referrerIDs),
	).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ReferrerID] = row.N
	}
	return out, nil
}
