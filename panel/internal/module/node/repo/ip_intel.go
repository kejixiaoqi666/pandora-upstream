package repo

// IP 情报数据集与拉取状态（迁移 00073_ip_intel.sql）。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// IPIntelDatasetMeta 是一份数据集的元数据（不含 data 本体）。
type IPIntelDatasetMeta struct {
	ID             uuid.UUID `gorm:"column:id"`
	Source         string    `gorm:"column:source"`
	FetchedAt      time.Time `gorm:"column:fetched_at"`
	SourceETag     string    `gorm:"column:source_etag"`
	SourceModified string    `gorm:"column:source_modified"`
	SHA256         string    `gorm:"column:sha256"`
	SizeBytes      int       `gorm:"column:size_bytes"`
	Rows4          int       `gorm:"column:rows4"`
	Rows6          int       `gorm:"column:rows6"`
	ASNs           int       `gorm:"column:asns"`
	Addrs4         int64     `gorm:"column:addrs4"`
	Active         bool      `gorm:"column:active"`
}

// IPIntelDatasetInsert 是要新存的一份数据集。
type IPIntelDatasetInsert struct {
	IPIntelDatasetMeta
	Data []byte
}

const ipIntelMetaCols = `id, source, fetched_at, source_etag, source_modified, sha256, size_bytes, rows4, rows6, asns, addrs4, active`

// ActiveIPIntelMeta 返回某来源当前生效的数据集元数据；没有返回 ok=false。
func (r *Repo) ActiveIPIntelMeta(ctx context.Context, source string) (IPIntelDatasetMeta, bool, error) {
	var out []IPIntelDatasetMeta
	err := r.d.Conn(ctx).Raw(`SELECT `+ipIntelMetaCols+` FROM ip_intel_datasets WHERE source = ? AND active`, source).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return IPIntelDatasetMeta{}, false, err
	}
	return out[0], true, nil
}

// ListIPIntelMeta 按拉取时间从新到旧列出某来源的数据集元数据（含上一版）。
func (r *Repo) ListIPIntelMeta(ctx context.Context, source string) ([]IPIntelDatasetMeta, error) {
	var out []IPIntelDatasetMeta
	err := r.d.Conn(ctx).Raw(`SELECT `+ipIntelMetaCols+` FROM ip_intel_datasets WHERE source = ? ORDER BY fetched_at DESC, created_at DESC`, source).Scan(&out).Error
	return out, err
}

// IPIntelData 读一份数据集的 gzip 原文。
func (r *Repo) IPIntelData(ctx context.Context, id uuid.UUID) ([]byte, error) {
	var out []struct {
		Data []byte `gorm:"column:data"`
	}
	if err := r.d.Conn(ctx).Raw(`SELECT data FROM ip_intel_datasets WHERE id = ?`, id).Scan(&out).Error; err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out[0].Data, nil
}

// StoreIPIntelDataset 在调用方的事务里存一份新数据集并设为生效：旧的生效版降为上一版，再删掉更早的（每个来源只留生效 + 上一版）。
func (r *Repo) StoreIPIntelDataset(ctx context.Context, in IPIntelDatasetInsert) error {
	c := r.d.Conn(ctx)
	if err := c.Exec(`UPDATE ip_intel_datasets SET active = false WHERE source = ? AND active`, in.Source).Error; err != nil {
		return err
	}
	if err := c.Exec(`
		INSERT INTO ip_intel_datasets (id, source, fetched_at, source_etag, source_modified, sha256, size_bytes, rows4, rows6, asns, addrs4, data, active)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, true)`,
		in.ID, in.Source, in.FetchedAt, in.SourceETag, in.SourceModified, in.SHA256, in.SizeBytes, in.Rows4, in.Rows6, in.ASNs, in.Addrs4, in.Data).Error; err != nil {
		return err
	}
	return c.Exec(`
		DELETE FROM ip_intel_datasets
		 WHERE source = ? AND id NOT IN (
		   SELECT id FROM ip_intel_datasets WHERE source = ? ORDER BY active DESC, fetched_at DESC, created_at DESC LIMIT 2)`,
		in.Source, in.Source).Error
}

// IPIntelStatusRow 是某来源最近一次拉取的结果。
type IPIntelStatusRow struct {
	Source              string     `gorm:"column:source"`
	LastAttemptAt       *time.Time `gorm:"column:last_attempt_at"`
	LastSuccessAt       *time.Time `gorm:"column:last_success_at"`
	LastError           string     `gorm:"column:last_error"`
	LastErrorAt         *time.Time `gorm:"column:last_error_at"`
	ConsecutiveFailures int        `gorm:"column:consecutive_failures"`
}

// GetIPIntelStatus 读某来源的拉取状态；没有记录返回 ok=false。
func (r *Repo) GetIPIntelStatus(ctx context.Context, source string) (IPIntelStatusRow, bool, error) {
	var out []IPIntelStatusRow
	err := r.d.Conn(ctx).Raw(`
		SELECT source, last_attempt_at, last_success_at, last_error, last_error_at, consecutive_failures
		  FROM ip_intel_status WHERE source = ?`, source).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return IPIntelStatusRow{}, false, err
	}
	return out[0], true, nil
}

// RecordIPIntelSuccess 记一次成功（含「源没变」）：清掉失败计数与错误。
func (r *Repo) RecordIPIntelSuccess(ctx context.Context, source string, at time.Time) error {
	return r.d.Conn(ctx).Exec(`
		INSERT INTO ip_intel_status (source, last_attempt_at, last_success_at, last_error, last_error_at, consecutive_failures)
		VALUES (?, ?, ?, '', NULL, 0)
		ON CONFLICT (source) DO UPDATE
		   SET last_attempt_at = EXCLUDED.last_attempt_at, last_success_at = EXCLUDED.last_success_at,
		       last_error = '', last_error_at = NULL, consecutive_failures = 0`,
		source, at, at).Error
}

// RecordIPIntelFailure 记一次失败：保留上次成功时间，失败计数加一。
func (r *Repo) RecordIPIntelFailure(ctx context.Context, source, reason string, at time.Time) error {
	if len(reason) > 1000 {
		reason = reason[:1000]
	}
	return r.d.Conn(ctx).Exec(`
		INSERT INTO ip_intel_status (source, last_attempt_at, last_error, last_error_at, consecutive_failures)
		VALUES (?, ?, ?, ?, 1)
		ON CONFLICT (source) DO UPDATE
		   SET last_attempt_at = EXCLUDED.last_attempt_at, last_error = EXCLUDED.last_error, last_error_at = EXCLUDED.last_error_at,
		       consecutive_failures = ip_intel_status.consecutive_failures + 1`,
		source, at, reason, at).Error
}
