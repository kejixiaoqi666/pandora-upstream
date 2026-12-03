package repo

// 历史数据的分级压缩：保留期内越旧留得越稀。规则与层级下限在库函数里（迁移 00142），这里只是调用。

import (
	"context"
	"time"
)

// TrimTrafficReports 调库函数 trim_node_traffic_reports(from, to, batch) 清空一批没有问题的上报的条目原文，返回改了几行。
func (r *Repo) TrimTrafficReports(ctx context.Context, from, to time.Time, batch int) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw("SELECT trim_node_traffic_reports(?, ?, ?)", from, to, batch).Scan(&n).Error
	return n, err
}

// RollupUserTrafficDay 把北京时间一天（dayStart 是当天零点，UTC 16:00）里其余 23 个小时的节点 × 订阅行并进零点那一行，
// 返回并掉的行数。字节饱和相加，updated_at 取最晚的；一条语句，重复执行什么都不做。
func (r *Repo) RollupUserTrafficDay(ctx context.Context, dayStart time.Time) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw(`
WITH d AS (
  DELETE FROM node_user_traffic_hourly
   WHERE hour_start > ? AND hour_start < ?
  RETURNING node_id, subscription_id, upload_bytes, download_bytes, billed_bytes, updated_at
), s AS (
  SELECT node_id, subscription_id, count(*) AS merged,
         least(sum(upload_bytes), 9223372036854775807)::bigint AS upload,
         least(sum(download_bytes), 9223372036854775807)::bigint AS download,
         least(sum(billed_bytes), 9223372036854775807)::bigint AS billed,
         max(updated_at) AS updated_at
    FROM d
   GROUP BY node_id, subscription_id
), up AS (
  INSERT INTO node_user_traffic_hourly AS u (hour_start, node_id, subscription_id, upload_bytes, download_bytes, billed_bytes, updated_at)
  SELECT ?, s.node_id, s.subscription_id, s.upload, s.download, s.billed, s.updated_at
    FROM s
   ORDER BY s.node_id, s.subscription_id
  ON CONFLICT (hour_start, node_id, subscription_id) DO UPDATE SET
    upload_bytes   = `+satSumSQL("u.upload_bytes", "EXCLUDED.upload_bytes")+`,
    download_bytes = `+satSumSQL("u.download_bytes", "EXCLUDED.download_bytes")+`,
    billed_bytes   = `+satSumSQL("u.billed_bytes", "EXCLUDED.billed_bytes")+`,
    updated_at     = greatest(u.updated_at, EXCLUDED.updated_at)
)
SELECT coalesce(sum(merged), 0)::bigint FROM s`, dayStart, dayStart.Add(24*time.Hour), dayStart).Scan(&n).Error
	return n, err
}
