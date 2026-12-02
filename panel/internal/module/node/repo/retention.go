package repo

import (
	"context"
	"time"
)

// PurgeMetrics 调库函数 purge_node_metrics(before, batch)，返回删除行数。
func (r *Repo) PurgeMetrics(ctx context.Context, before time.Time, batch int) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw("SELECT purge_node_metrics(?, ?)", before, batch).Scan(&n).Error
	return n, err
}
