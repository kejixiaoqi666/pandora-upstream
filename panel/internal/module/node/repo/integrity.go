package repo

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/integrity"
)

// RetiredRuntimeRows 只读查退役节点残留的运行状态，兼查原因和状态时间；正常退役行全部为空。
func (r *Repo) RetiredRuntimeRows(ctx context.Context) ([]integrity.Row, error) {
	var out []integrity.Row
	err := r.d.Conn(ctx).Raw(`SELECT id::text AS id, count(*) OVER () AS n FROM nodes
 WHERE serving_status = 'retired' AND (runtime_status IS NOT NULL OR runtime_reason IS NOT NULL
 OR runtime_reason_node_id IS NOT NULL OR runtime_state_at IS NOT NULL)
 ORDER BY id DESC LIMIT ?`, integrity.SampleLimit).Scan(&out).Error
	return out, err
}

// LongOfflineServerRows 取「在用却长时间没心跳」的服务器：状态 ready、名下有在役节点，心跳早于 before 或从没心跳过。
// 样例是服务器 id，离线最久的在前（从没心跳的排最前）。
func (r *Repo) LongOfflineServerRows(ctx context.Context, before time.Time) ([]integrity.Row, error) {
	var out []integrity.Row
	err := r.d.Conn(ctx).Raw(`SELECT s.id::text AS id, count(*) OVER () AS n FROM servers s
 WHERE s.deleted_at IS NULL AND s.status = 'ready'
   AND (s.last_heartbeat_at IS NULL OR s.last_heartbeat_at < ?)
   AND EXISTS (SELECT 1 FROM nodes n WHERE n.server_id = s.id AND n.deleted_at IS NULL AND n.serving_status = 'active')
 ORDER BY s.last_heartbeat_at ASC NULLS FIRST, s.id LIMIT ?`, before, integrity.SampleLimit).Scan(&out).Error
	return out, err
}
