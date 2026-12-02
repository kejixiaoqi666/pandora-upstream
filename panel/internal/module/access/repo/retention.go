package repo

import (
	"context"
	"time"
)

const dayLayout = "2006-01-02"

// PurgeWindows 删窗口登记里结束时间早于 before 的一批（最多 batch 行），返回删除行数。
func (r *Repo) PurgeWindows(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM access_windows w
		 USING (SELECT server_id, window_start, window_end
		          FROM access_windows
		         WHERE window_end < ?
		         ORDER BY window_end
		         LIMIT ?) d
		 WHERE w.server_id = d.server_id AND w.window_start = d.window_start AND w.window_end = d.window_end`,
		before, batch)
	return res.RowsAffected, res.Error
}

// PurgeDaily 删日汇总里日期早于 before 那一天的一批，返回删除行数。
func (r *Repo) PurgeDaily(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM access_daily
		 WHERE ctid = ANY (ARRAY(SELECT ctid
		                           FROM access_daily
		                          WHERE day < ?::date
		                          ORDER BY day
		                          LIMIT ?))`,
		before.UTC().Format(dayLayout), batch)
	return res.RowsAffected, res.Error
}

// PurgeGaps 删缺口说明里窗口结束时间早于 before 的一批，返回删除行数。
func (r *Repo) PurgeGaps(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM access_gaps g
		 USING (SELECT server_id, window_start, window_end, reason
		          FROM access_gaps
		         WHERE window_end < ?
		         ORDER BY window_end
		         LIMIT ?) d
		 WHERE g.server_id = d.server_id AND g.window_start = d.window_start AND g.window_end = d.window_end AND g.reason = d.reason`,
		before, batch)
	return res.RowsAffected, res.Error
}

// PurgeRelay 删自家中转 IP 记录里日期早于 before 那一天的一批，返回删除行数。
func (r *Repo) PurgeRelay(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM access_relay_daily
		 WHERE ctid = ANY (ARRAY(SELECT ctid
		                           FROM access_relay_daily
		                          WHERE day < ?::date
		                          ORDER BY day
		                          LIMIT ?))`,
		before.UTC().Format(dayLayout), batch)
	return res.RowsAffected, res.Error
}
