package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// OwnSourceRow 是一条「自己的机器」标记（00153）：只是标记，不是豁免。
type OwnSourceRow struct {
	ID        uuid.UUID  `gorm:"column:id"`
	Prefix    string     `gorm:"column:prefix"` // CIDR 文本
	Note      string     `gorm:"column:note"`
	CreatedBy *uuid.UUID `gorm:"column:created_by"`
	CreatedAt time.Time  `gorm:"column:created_at"`
}

// ListOwnSources 列出全部「自己的机器」标记，新的在前（条数是管理员手工标的量级，不分页）。
func (r *Repo) ListOwnSources(ctx context.Context) ([]OwnSourceRow, error) {
	var out []OwnSourceRow
	err := r.d.Conn(ctx).Raw(`
		SELECT id, prefix::text AS prefix, note, created_by, created_at
		  FROM node_defense_own_sources ORDER BY created_at DESC, id`).Scan(&out).Error
	return out, err
}

// InsertOwnSource 新增一条标记；同一网段已标过时返回 inserted=false（不覆盖）。
func (r *Repo) InsertOwnSource(ctx context.Context, in OwnSourceRow) (inserted bool, err error) {
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_own_sources (id, prefix, note, created_by, created_at)
		VALUES (?, ?::cidr, ?, ?, ?) ON CONFLICT (prefix) DO NOTHING`,
		in.ID, in.Prefix, in.Note, in.CreatedBy, in.CreatedAt)
	return res.RowsAffected == 1, res.Error
}

// DeleteOwnSource 删一条标记，返回被删的那一行；不存在返回 ok=false。
func (r *Repo) DeleteOwnSource(ctx context.Context, id uuid.UUID) (OwnSourceRow, bool, error) {
	var out []OwnSourceRow
	err := r.d.Conn(ctx).Raw(`
		DELETE FROM node_defense_own_sources WHERE id = ?
		RETURNING id, prefix::text AS prefix, note, created_by, created_at`, id).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return OwnSourceRow{}, false, err
	}
	return out[0], true, nil
}
