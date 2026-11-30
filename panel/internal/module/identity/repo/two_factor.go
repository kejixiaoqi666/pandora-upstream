package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm/clause"
)

// TOTPRow 是 user_totp 的一行（两步验证的密钥）。EnabledAt 为空是还没输对第一个码的待开启状态。
type TOTPRow struct {
	UserID    uuid.UUID  `gorm:"column:user_id"`
	SecretEnc []byte     `gorm:"column:secret_enc"`
	EnabledAt *time.Time `gorm:"column:enabled_at"`
	LastStep  int64      `gorm:"column:last_step"`
}

// recoveryRow 是插入 user_totp_recovery 的一行（一次 INSERT 写完一组）。
type recoveryRow struct {
	UserID   uuid.UUID `gorm:"column:user_id"`
	CodeHash []byte    `gorm:"column:code_hash"`
}

// TOTP 读这个用户的两步验证行；没有 ok 为 false。lock 为真时加 FOR UPDATE（开启、关闭、验码在同一事务里串行）。
func (r *Repo) TOTP(ctx context.Context, userID uuid.UUID, lock bool) (TOTPRow, bool, error) {
	var rows []TOTPRow
	q := r.d.Conn(ctx).Table("user_totp").
		Select("user_id, secret_enc, enabled_at, last_step").Where("user_id = ?", userID)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.Scan(&rows).Error; err != nil {
		return TOTPRow{}, false, mapErr(err)
	}
	if len(rows) == 0 {
		return TOTPRow{}, false, nil
	}
	return rows[0], true, nil
}

// PutPendingTOTP 写一把待开启的密钥：没有行就插，有待开启的就覆盖；已经开启的不动，返回 false。
func (r *Repo) PutPendingTOTP(ctx context.Context, userID uuid.UUID, secretEnc []byte) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`INSERT INTO user_totp (user_id, secret_enc) VALUES (?, ?)
		 ON CONFLICT (user_id) DO UPDATE SET secret_enc = EXCLUDED.secret_enc, created_at = now(), last_step = 0
		  WHERE user_totp.enabled_at IS NULL`, userID, secretEnc)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected > 0, nil
}

// EnableTOTP 把待开启的密钥转为开启，记下首个码的时间片，换上一组新的恢复码哈希；不是待开启状态返回 false。
func (r *Repo) EnableTOTP(ctx context.Context, userID uuid.UUID, step int64, codeHashes [][]byte, at time.Time) (bool, error) {
	db := r.d.Conn(ctx)
	res := db.Exec(
		`UPDATE user_totp SET enabled_at = ?, last_step = ? WHERE user_id = ? AND enabled_at IS NULL`, at, step, userID)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	if res.RowsAffected == 0 {
		return false, nil
	}
	if err := r.ReplaceRecoveryCodes(ctx, userID, codeHashes); err != nil {
		return false, err
	}
	return true, nil
}

// ReplaceRecoveryCodes 删掉这个用户的全部恢复码（用过的、没用过的），换成 codeHashes。调用方在事务里、已锁住 user_totp 那一行。
func (r *Repo) ReplaceRecoveryCodes(ctx context.Context, userID uuid.UUID, codeHashes [][]byte) error {
	db := r.d.Conn(ctx)
	if err := db.Exec(`DELETE FROM user_totp_recovery WHERE user_id = ?`, userID).Error; err != nil {
		return mapErr(err)
	}
	rows := make([]recoveryRow, 0, len(codeHashes))
	for _, h := range codeHashes {
		rows = append(rows, recoveryRow{UserID: userID, CodeHash: h})
	}
	if err := db.Table("user_totp_recovery").Create(&rows).Error; err != nil {
		return mapErr(err)
	}
	return nil
}

// AdvanceTOTPStep 记下这次用过的时间片；只有比上次大才写（同一时间片的码不能用第二次），返回是否写了。
func (r *Repo) AdvanceTOTPStep(ctx context.Context, userID uuid.UUID, step int64) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE user_totp SET last_step = ? WHERE user_id = ? AND enabled_at IS NOT NULL AND last_step < ?`,
		step, userID, step)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected > 0, nil
}

// UseRecoveryCode 用掉一个恢复码；没有这个码、已用过、或两步验证没开，返回 false。
func (r *Repo) UseRecoveryCode(ctx context.Context, userID uuid.UUID, codeHash []byte, at time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE user_totp_recovery SET used_at = ?
		  WHERE user_id = ? AND code_hash = ? AND used_at IS NULL
		    AND EXISTS (SELECT 1 FROM user_totp t WHERE t.user_id = ? AND t.enabled_at IS NOT NULL)`,
		at, userID, codeHash, userID)
	if res.Error != nil {
		return false, mapErr(res.Error)
	}
	return res.RowsAffected > 0, nil
}

// RecoveryCodesLeft 数还没用的恢复码。
func (r *Repo) RecoveryCodesLeft(ctx context.Context, userID uuid.UUID) (int, error) {
	var n int64
	if err := r.d.Conn(ctx).Raw(
		`SELECT count(*) FROM user_totp_recovery WHERE user_id = ? AND used_at IS NULL`, userID,
	).Scan(&n).Error; err != nil {
		return 0, mapErr(err)
	}
	return int(n), nil
}

// DeleteTOTP 删掉这个用户的密钥与恢复码；返回删之前是不是开着。
func (r *Repo) DeleteTOTP(ctx context.Context, userID uuid.UUID) (bool, error) {
	db := r.d.Conn(ctx)
	if err := db.Exec(`DELETE FROM user_totp_recovery WHERE user_id = ?`, userID).Error; err != nil {
		return false, mapErr(err)
	}
	var enabled []bool
	if err := db.Raw(
		`DELETE FROM user_totp WHERE user_id = ? RETURNING enabled_at IS NOT NULL`, userID,
	).Scan(&enabled).Error; err != nil {
		return false, mapErr(err)
	}
	return len(enabled) > 0 && enabled[0], nil
}
