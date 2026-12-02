package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// DoHKeyRow 是 subscription_doh_keys 表的一行（不含哈希以外的秘密；哈希只用于查找）。
type DoHKeyRow struct {
	ID           uuid.UUID  `gorm:"column:id"`
	Label        string     `gorm:"column:label"`
	KeyHint      string     `gorm:"column:key_hint"`
	LimitPerHour int        `gorm:"column:limit_per_hour"`
	Status       string     `gorm:"column:status"`
	Note         string     `gorm:"column:note"`
	CreatedAt    time.Time  `gorm:"column:created_at"`
	RevokedAt    *time.Time `gorm:"column:revoked_at"`
	LastUsedAt   *time.Time `gorm:"column:last_used_at"`
}

// DoHKeyInsert 是新建一把密钥要写的列。
type DoHKeyInsert struct {
	ID           uuid.UUID
	Label        string
	KeyHash      []byte
	KeyHint      string
	LimitPerHour int
	Note         string
}

const dohKeyCols = "id, label, key_hint, limit_per_hour, status, note, created_at, revoked_at, last_used_at"

// InsertDoHKey 新建密钥；标签重复回 ErrDuplicate。
func (r *Repo) InsertDoHKey(ctx context.Context, in DoHKeyInsert) (DoHKeyRow, error) {
	var row DoHKeyRow
	err := r.d.Conn(ctx).Raw(
		"INSERT INTO subscription_doh_keys (id, label, key_hash, key_hint, limit_per_hour, note) VALUES (?, ?, ?, ?, ?, ?) RETURNING "+dohKeyCols,
		in.ID, in.Label, in.KeyHash, in.KeyHint, in.LimitPerHour, in.Note,
	).Scan(&row).Error
	return row, mapErr(err)
}

// ListDoHKeys 按创建时间列出全部密钥（含已吊销的）。
func (r *Repo) ListDoHKeys(ctx context.Context) ([]DoHKeyRow, error) {
	var rows []DoHKeyRow
	err := r.d.Conn(ctx).Raw("SELECT " + dohKeyCols + " FROM subscription_doh_keys ORDER BY created_at, id").Scan(&rows).Error
	return rows, mapErr(err)
}

// DoHKeyByHash 按密钥哈希取一行（唯一索引等值查）；不存在返回 found=false。
func (r *Repo) DoHKeyByHash(ctx context.Context, hash []byte) (DoHKeyRow, bool, error) {
	var rows []DoHKeyRow
	err := r.d.Conn(ctx).Raw("SELECT "+dohKeyCols+" FROM subscription_doh_keys WHERE key_hash = ?", hash).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return DoHKeyRow{}, false, mapErr(err)
	}
	return rows[0], true, nil
}

// DoHKeyByID 取一行并加行锁（改限额、吊销前读）。
func (r *Repo) DoHKeyByID(ctx context.Context, id uuid.UUID) (DoHKeyRow, bool, error) {
	var rows []DoHKeyRow
	err := r.d.Conn(ctx).Raw("SELECT "+dohKeyCols+" FROM subscription_doh_keys WHERE id = ? FOR UPDATE", id).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return DoHKeyRow{}, false, mapErr(err)
	}
	return rows[0], true, nil
}

// UpdateDoHKey 改限额与备注。
func (r *Repo) UpdateDoHKey(ctx context.Context, id uuid.UUID, limitPerHour int, note string) error {
	return mapErr(r.d.Conn(ctx).Exec(
		"UPDATE subscription_doh_keys SET limit_per_hour = ?, note = ? WHERE id = ?", limitPerHour, note, id).Error)
}

// RevokeDoHKey 吊销密钥；已吊销的不动。返回是否真的改了一行。
func (r *Repo) RevokeDoHKey(ctx context.Context, id uuid.UUID, now time.Time) (bool, error) {
	res := r.d.Conn(ctx).Exec(
		"UPDATE subscription_doh_keys SET status = 'revoked', revoked_at = ? WHERE id = ? AND status = 'active'", now, id)
	return res.RowsAffected > 0, mapErr(res.Error)
}

// TouchDoHKey 记最近使用时间；距上次不足 minGap 就不写（读路径上不无条件 UPDATE）。
func (r *Repo) TouchDoHKey(ctx context.Context, id uuid.UUID, now time.Time, minGap time.Duration) error {
	return mapErr(r.d.Conn(ctx).Exec(
		"UPDATE subscription_doh_keys SET last_used_at = ? WHERE id = ? AND (last_used_at IS NULL OR last_used_at < ?)",
		now, id, now.Add(-minGap)).Error)
}
