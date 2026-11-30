package repo

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// 迁入账号的旧口令哈希（user_legacy_passwords，迁移专用）：登录时验过就换成 Argon2id，写 user_passwords 的触发器会同步删掉这一行。

// LegacyPassword 取账号的旧口令哈希；没有返回 ok=false。
func (r *Repo) LegacyPassword(ctx context.Context, userID uuid.UUID) (algo, hash string, ok bool, err error) {
	var row struct {
		Algo string `gorm:"column:algo"`
		Hash string `gorm:"column:hash"`
	}
	err = r.d.Conn(ctx).Raw("SELECT algo, hash FROM user_legacy_passwords WHERE user_id = ?", userID).Scan(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	if row.Hash == "" {
		return "", "", false, nil
	}
	return row.Algo, row.Hash, true, nil
}

// PurgeLegacyPasswords 分批删除导入时间早于 before 的旧口令哈希。
func (r *Repo) PurgeLegacyPasswords(ctx context.Context, before time.Time, batch int) (int, error) {
	res := r.d.Conn(ctx).Exec(
		`DELETE FROM user_legacy_passwords WHERE user_id IN (
		   SELECT user_id FROM user_legacy_passwords WHERE imported_at < ? ORDER BY imported_at LIMIT ?)`,
		before, batch,
	)
	if res.Error != nil {
		return 0, mapErr(res.Error)
	}
	return int(res.RowsAffected), nil
}
