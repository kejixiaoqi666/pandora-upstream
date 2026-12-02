package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// ReportNodeCountsRow 是看板节点计数查询的一行聚合结果。
type ReportNodeCountsRow struct {
	Total  int64 `gorm:"column:total"`
	Online int64 `gorm:"column:online"`
}

// ReportNodeCounts 一条 SQL 数出未删除、未退役且 serving_status='active' 的节点总数与在线数（active 且服务器心跳在 onlineSince 之后）。
func (r *Repo) ReportNodeCounts(ctx context.Context, onlineSince time.Time) (ReportNodeCountsRow, error) {
	var out ReportNodeCountsRow
	err := r.d.Conn(ctx).Raw(`
SELECT count(*) AS total,
       count(*) FILTER (WHERE s.last_heartbeat_at >= ?) AS online
  FROM nodes n LEFT JOIN servers s ON s.id = n.server_id
 WHERE n.deleted_at IS NULL AND n.serving_status = 'active'`, onlineSince).Scan(&out).Error
	if err != nil {
		return ReportNodeCountsRow{}, err
	}
	return out, nil
}

// OfflineNodeRow 是失联节点样例查询的一行（含窗口聚合的总数与最长失联秒数）。
type OfflineNodeRow struct {
	ID      uuid.UUID `gorm:"column:id"`
	Name    string    `gorm:"column:name"`
	Total   int64     `gorm:"column:total"`
	Longest *int64    `gorm:"column:longest"`
}

// OfflineNodes 一条 SQL 取 active 但服务器从没心跳或心跳早于 onlineSince 的节点样例。
func (r *Repo) OfflineNodes(ctx context.Context, now, onlineSince time.Time, limit int) ([]OfflineNodeRow, error) {
	var out []OfflineNodeRow
	err := r.d.Conn(ctx).Raw(`
SELECT n.id, coalesce(nullif(n.display_name, ''), n.name) AS name,
       count(*) OVER () AS total,
       floor(extract(epoch FROM ?::timestamptz - min(s.last_heartbeat_at) OVER ()))::bigint AS longest
  FROM nodes n LEFT JOIN servers s ON s.id = n.server_id
 WHERE n.deleted_at IS NULL AND n.serving_status = 'active'
   AND (s.last_heartbeat_at IS NULL OR s.last_heartbeat_at < ?)
 ORDER BY s.last_heartbeat_at ASC NULLS LAST, n.id
 LIMIT ?`, now, onlineSince, limit).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CertAttentionRow 是证书要处理的节点样例查询的一行（含窗口聚合的总数与分项数）。
type CertAttentionRow struct {
	ID       uuid.UUID `gorm:"column:id"`
	Name     string    `gorm:"column:name"`
	Total    int64     `gorm:"column:total"`
	Failing  int64     `gorm:"column:failing_total"`
	Expiring int64     `gorm:"column:expiring_total"`
}

// CertAttentionBaseCond 是「证书要看」的候选节点（节点别名 n）：未删除、在役、报过证书状态。
const CertAttentionBaseCond = `n.deleted_at IS NULL AND n.serving_status = 'active' AND n.cert_state_at IS NOT NULL`

// CertFailingCond 判定申请或续期失败（节点别名 n）。
const CertFailingCond = `n.cert_error_code IS NOT NULL`

// CertExpiringCond 判定证书快到期或已过期（节点别名 n）；两个占位符依次是 IP 证书门槛（?::timestamptz）、域名证书门槛（?::timestamptz）。
const CertExpiringCond = `n.cert_not_after IS NOT NULL AND n.cert_not_after < CASE
            WHEN n.cert_identifier ~ '^[0-9.]+$' OR strpos(n.cert_identifier, ':') > 0
            THEN ?::timestamptz
            ELSE ?::timestamptz
          END`

// CertAttentionNodes 一条 SQL 取证书要处理的节点样例（口径见 service.CertAttentionNodes）。
func (r *Repo) CertAttentionNodes(ctx context.Context, ipDeadline, domainDeadline time.Time, limit int) ([]CertAttentionRow, error) {
	var out []CertAttentionRow
	err := r.d.Conn(ctx).Raw(`
WITH cand AS (
  SELECT n.id,
         coalesce(nullif(n.display_name, ''), n.name) AS name,
         n.cert_not_after,
         (`+CertFailingCond+`) AS failing,
         (`+CertExpiringCond+`) AS expiring
    FROM nodes n
   WHERE `+CertAttentionBaseCond+`
)
SELECT id, name,
       count(*) OVER () AS total,
       count(*) FILTER (WHERE failing) OVER () AS failing_total,
       count(*) FILTER (WHERE expiring) OVER () AS expiring_total
  FROM cand
 WHERE failing OR expiring
 ORDER BY cert_not_after ASC NULLS FIRST, id
 LIMIT ?`, ipDeadline, domainDeadline, limit).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ServedNodeAppliedRow 是在 ServedOnServerCond 上的节点及其已应用配置摘要。
type ServedNodeAppliedRow struct {
	NodeID        uuid.UUID `gorm:"column:node_id"`
	ServerID      uuid.UUID `gorm:"column:server_id"`
	AppliedSHA256 *string   `gorm:"column:applied_config_sha256"`
}

// ServedNodeApplied 一条 SQL 列出应跑在服务器上的节点及 applied_config_sha256。
func (r *Repo) ServedNodeApplied(ctx context.Context) ([]ServedNodeAppliedRow, error) {
	var out []ServedNodeAppliedRow
	err := r.d.Conn(ctx).Raw(`
SELECT n.id AS node_id, n.server_id, n.applied_config_sha256
  FROM nodes n JOIN servers s ON s.id = n.server_id
 WHERE ` + ServedOnServerCond).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	return out, nil
}
