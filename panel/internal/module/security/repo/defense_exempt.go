package repo

// 认证来源回放与基础设施豁免（迁移 00074_node_defense_exemptions.sql）。

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
)

// AuthSourceRow 是一个认证成功过的机房 / 扫描器类来源。
type AuthSourceRow struct {
	Source     string    `gorm:"column:source"` // host(source)：IPv4 地址或 IPv6 /64 前缀地址
	Kind       string    `gorm:"column:kind"`
	Confidence string    `gorm:"column:confidence"`
	Domestic   bool      `gorm:"column:domestic"`
	ASN        int64     `gorm:"column:asn"`
	ASName     string    `gorm:"column:as_name"`
	Country    string    `gorm:"column:country"`
	FirstSeen  time.Time `gorm:"column:first_seen"`
	LastSeen   time.Time `gorm:"column:last_seen"`
	Hits       int64     `gorm:"column:hits"`
}

// UpsertAuthSource 记一次认证成功：新来源插入；已有的更新最近时间、次数加一，并以最新的归类覆盖（数据集更新后归类可能变）。
func (r *Repo) UpsertAuthSource(ctx context.Context, in AuthSourceRow, at time.Time) error {
	return r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_auth_sources (source, kind, confidence, domestic, asn, as_name, country, first_seen, last_seen, hits)
		VALUES (?::inet, ?, ?, ?, ?, ?, ?, ?, ?, 1)
		ON CONFLICT (source) DO UPDATE
		   SET kind = EXCLUDED.kind, confidence = EXCLUDED.confidence, domestic = EXCLUDED.domestic, asn = EXCLUDED.asn,
		       as_name = EXCLUDED.as_name, country = EXCLUDED.country,
		       last_seen = GREATEST(node_defense_auth_sources.last_seen, EXCLUDED.last_seen),
		       hits = node_defense_auth_sources.hits + 1`,
		in.Source, in.Kind, in.Confidence, in.Domestic, in.ASN, in.ASName, in.Country, at, at).Error
}

// ListAuthSources 列出 last_seen 不早于 since 的来源，最近的在前。
func (r *Repo) ListAuthSources(ctx context.Context, since time.Time) ([]AuthSourceRow, error) {
	var out []AuthSourceRow
	err := r.d.Conn(ctx).Raw(`
		SELECT host(source) AS source, kind, confidence, domestic, asn, as_name, country, first_seen, last_seen, hits
		  FROM node_defense_auth_sources WHERE last_seen >= ? ORDER BY last_seen DESC, source`, since).Scan(&out).Error
	return out, err
}

// PurgeAuthSources 删一批 last_seen 早于 before 的来源（最多 batch 行）。
func (r *Repo) PurgeAuthSources(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM node_defense_auth_sources s
		 USING (SELECT source FROM node_defense_auth_sources WHERE last_seen < ? ORDER BY last_seen LIMIT ?) d
		 WHERE s.source = d.source`, before, batch)
	return res.RowsAffected, res.Error
}

// StartDefenseObservation 记下「开始记录认证来源」的时间；已有记录则不动。
func (r *Repo) StartDefenseObservation(ctx context.Context, at time.Time) error {
	return r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_observation (id, started_at) VALUES (true, ?) ON CONFLICT (id) DO NOTHING`, at).Error
}

// DefenseObservationStart 读开始记录的时间；还没开始返回 nil。
func (r *Repo) DefenseObservationStart(ctx context.Context) (*time.Time, error) {
	var out []struct {
		StartedAt time.Time `gorm:"column:started_at"`
	}
	if err := r.d.Conn(ctx).Raw(`SELECT started_at FROM node_defense_observation WHERE id`).Scan(&out).Error; err != nil || len(out) == 0 {
		return nil, err
	}
	t := out[0].StartedAt
	return &t, nil
}

// ExemptionRow 是一条人工豁免。
type ExemptionRow struct {
	ID        uuid.UUID  `gorm:"column:id"`
	Prefix    string     `gorm:"column:prefix"` // CIDR 文本
	Note      string     `gorm:"column:note"`
	CreatedBy *uuid.UUID `gorm:"column:created_by"`
	CreatedAt time.Time  `gorm:"column:created_at"`
	ExpiresAt *time.Time `gorm:"column:expires_at"`
}

// ListExemptions 列出人工豁免（含已到期的，由调用方判断），新的在前。
func (r *Repo) ListExemptions(ctx context.Context) ([]ExemptionRow, error) {
	var out []ExemptionRow
	err := r.d.Conn(ctx).Raw(`
		SELECT id, prefix::text AS prefix, note, created_by, created_at, expires_at
		  FROM node_defense_exemptions ORDER BY created_at DESC, id`).Scan(&out).Error
	return out, err
}

// InsertExemption 新增一条人工豁免；同一网段已有时返回 inserted=false（不覆盖）。
func (r *Repo) InsertExemption(ctx context.Context, in ExemptionRow) (inserted bool, err error) {
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_exemptions (id, prefix, note, created_by, created_at, expires_at)
		VALUES (?, ?::cidr, ?, ?, ?, ?) ON CONFLICT (prefix) DO NOTHING`,
		in.ID, in.Prefix, in.Note, in.CreatedBy, in.CreatedAt, in.ExpiresAt)
	return res.RowsAffected == 1, res.Error
}

// DeleteExemption 删一条人工豁免，返回被删的那一行；不存在返回 ok=false。
func (r *Repo) DeleteExemption(ctx context.Context, id uuid.UUID) (ExemptionRow, bool, error) {
	var out []ExemptionRow
	err := r.d.Conn(ctx).Raw(`
		DELETE FROM node_defense_exemptions WHERE id = ?
		RETURNING id, prefix::text AS prefix, note, created_by, created_at, expires_at`, id).Scan(&out).Error
	if err != nil || len(out) == 0 {
		return ExemptionRow{}, false, err
	}
	return out[0], true, nil
}

// 按域名的人工豁免（迁移 00219_node_defense_exemption_hosts.sql）。

// ExemptionHostRow 是一条按域名的人工豁免。AddrList 是最近一次成功解析的地址（逗号分隔的文本，用 Addrs 取切片）。
type ExemptionHostRow struct {
	ID           uuid.UUID  `gorm:"column:id"`
	Hostname     string     `gorm:"column:hostname"`
	Note         string     `gorm:"column:note"`
	CreatedBy    *uuid.UUID `gorm:"column:created_by"`
	CreatedAt    time.Time  `gorm:"column:created_at"`
	ExpiresAt    *time.Time `gorm:"column:expires_at"`
	AddrList     string     `gorm:"column:addr_list"`
	ResolvedAt   *time.Time `gorm:"column:resolved_at"`
	ResolveError string     `gorm:"column:resolve_error"`
}

// Addrs 返回最近一次成功解析的地址。
func (h ExemptionHostRow) Addrs() []string {
	if h.AddrList == "" {
		return nil
	}
	return strings.Split(h.AddrList, ",")
}

const exemptionHostCols = `id, hostname, note, created_by, created_at, expires_at,
	coalesce(array_to_string(array(SELECT host(a) FROM unnest(addrs) a ORDER BY a), ','), '') AS addr_list,
	resolved_at, resolve_error`

// ListExemptionHosts 列出按域名的人工豁免（含已到期的，由调用方判断），新的在前。
func (r *Repo) ListExemptionHosts(ctx context.Context) ([]ExemptionHostRow, error) {
	var out []ExemptionHostRow
	err := r.d.Conn(ctx).Raw(`SELECT ` + exemptionHostCols + ` FROM node_defense_exemption_hosts ORDER BY created_at DESC, id`).
		Scan(&out).Error
	return out, err
}

// InsertExemptionHost 新增一条按域名的豁免；同名已有时返回 inserted=false（不覆盖）。
func (r *Repo) InsertExemptionHost(ctx context.Context, in ExemptionHostRow) (inserted bool, err error) {
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_exemption_hosts (id, hostname, note, created_by, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT (hostname) DO NOTHING`,
		in.ID, in.Hostname, in.Note, in.CreatedBy, in.CreatedAt, in.ExpiresAt)
	return res.RowsAffected == 1, res.Error
}

// DeleteExemptionHost 删一条按域名的豁免，返回被删的那一行；不存在返回 ok=false。
func (r *Repo) DeleteExemptionHost(ctx context.Context, id uuid.UUID) (ExemptionHostRow, bool, error) {
	var out []ExemptionHostRow
	err := r.d.Conn(ctx).Raw(`DELETE FROM node_defense_exemption_hosts WHERE id = ? RETURNING `+exemptionHostCols, id).
		Scan(&out).Error
	if err != nil || len(out) == 0 {
		return ExemptionHostRow{}, false, err
	}
	return out[0], true, nil
}

// SetExemptionHostResolved 记一次成功解析：地址集整体替换，清空错误。addrs 是规整过的地址文本。
func (r *Repo) SetExemptionHostResolved(ctx context.Context, id uuid.UUID, addrs []string, at time.Time) error {
	return r.d.Conn(ctx).Exec(`
		UPDATE node_defense_exemption_hosts
		   SET addrs = ARRAY(SELECT x::inet FROM unnest(string_to_array(?, ',')) x WHERE x <> ''),
		       resolved_at = ?, resolve_error = ''
		 WHERE id = ?`, strings.Join(addrs, ","), at, id).Error
}

// SetExemptionHostError 记一次解析失败：地址集保持上一次的结果。
func (r *Repo) SetExemptionHostError(ctx context.Context, id uuid.UUID, reason string) error {
	return r.d.Conn(ctx).Exec(`UPDATE node_defense_exemption_hosts SET resolve_error = ? WHERE id = ?`, reason, id).Error
}
