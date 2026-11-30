package repo

import (
	"context"
	"time"
)

// ServerDiagnosticsRow 仅输出生命周期与心跳聚合，不返回服务器标识或地址。
type ServerDiagnosticsRow struct{ Ready, Stale, Draining, Retired, IdentityLost int64 }

func (r *Repo) ServerDiagnostics(ctx context.Context, now, freshSince time.Time) (ServerDiagnosticsRow, error) {
	var out ServerDiagnosticsRow
	err := r.d.Conn(ctx).Raw(`SELECT
 count(*) FILTER (WHERE s.status = 'ready') AS ready,
 count(*) FILTER (WHERE s.status IN ('ready','draining','maintenance') AND (s.last_heartbeat_at IS NULL OR s.last_heartbeat_at < ?)) AS stale,
 count(*) FILTER (WHERE s.status = 'draining') AS draining,
 count(*) FILTER (WHERE s.status = 'retired') AS retired,
 count(*) FILTER (WHERE s.status IN ('ready','draining','maintenance') AND NOT EXISTS
 (SELECT 1 FROM server_identities i WHERE i.server_id=s.id AND i.status='active' AND i.expires_at > ?)) AS identity_lost
 FROM servers s WHERE s.deleted_at IS NULL`, freshSince, now).Scan(&out).Error
	return out, err
}
