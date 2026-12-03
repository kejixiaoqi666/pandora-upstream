package repo

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// PurgedIdentity 是 purged_identities 的一行里后台要显示的部分（只有邮箱指纹，没有邮箱）。
type PurgedIdentity struct {
	PurgedUserID uuid.UUID `gorm:"column:purged_user_id"`
	PurgedAt     time.Time `gorm:"column:purged_at"`
	Reason       string    `gorm:"column:reason"`
}

// PurgeCounts 调库函数 user_purge_counts(用户)，返回各类数据的条数（预览用，只读）。
func (r *Repo) PurgeCounts(ctx context.Context, userID uuid.UUID) (map[string]int64, error) {
	var raw string
	if err := r.d.Conn(ctx).Raw("SELECT user_purge_counts(?)::text", userID).Scan(&raw).Error; err != nil {
		return nil, mapErr(err)
	}
	return decodeCounts(raw)
}

// PurgeUserData 调库函数 purge_user_data(用户)：物理清掉已注销用户名下的非账务数据，返回清掉的条数。
// 函数是 SECURITY DEFINER，只认已注销的非管理员用户（见 00118）。
func (r *Repo) PurgeUserData(ctx context.Context, userID uuid.UUID) (map[string]int64, error) {
	var raw string
	if err := r.d.Conn(ctx).Raw("SELECT purge_user_data(?)::text", userID).Scan(&raw).Error; err != nil {
		return nil, mapErr(err)
	}
	return decodeCounts(raw)
}

func decodeCounts(raw string) (map[string]int64, error) {
	out := map[string]int64{}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, err
	}
	return out, nil
}

// InsertPurgedIdentity 记一条被彻底删除的身份（邮箱指纹、被删的用户 id、原因）。
func (r *Repo) InsertPurgedIdentity(ctx context.Context, emailHMAC []byte, userID uuid.UUID, reason string) error {
	return mapErr(r.d.Conn(ctx).Exec(
		"INSERT INTO purged_identities (email_hmac, purged_user_id, reason) VALUES (decode(?, 'hex'), ?, ?)",
		hex.EncodeToString(emailHMAC), userID, reason,
	).Error)
}

// MarkReregistered 把还没标记的同指纹记录标成「已由 newUserID 再次注册」，返回标了几条。
func (r *Repo) MarkReregistered(ctx context.Context, emailHMAC []byte, newUserID uuid.UUID, at time.Time) (int64, error) {
	res := r.d.Conn(ctx).Exec(
		`UPDATE purged_identities SET reregistered_user_id = ?, reregistered_at = ?
		 WHERE email_hmac = decode(?, 'hex') AND reregistered_user_id IS NULL`,
		newUserID, at, hex.EncodeToString(emailHMAC),
	)
	if res.Error != nil {
		return 0, mapErr(res.Error)
	}
	return res.RowsAffected, nil
}

// PurgedBefore 列出这个用户（再次注册者）名下标记过的、更早被彻底删除的身份，新的在前。
func (r *Repo) PurgedBefore(ctx context.Context, userID uuid.UUID) ([]PurgedIdentity, error) {
	var rows []PurgedIdentity
	err := r.d.Conn(ctx).Raw(
		`SELECT purged_user_id, purged_at, reason FROM purged_identities
		 WHERE reregistered_user_id = ? ORDER BY purged_at DESC`, userID,
	).Scan(&rows).Error
	return rows, mapErr(err)
}
