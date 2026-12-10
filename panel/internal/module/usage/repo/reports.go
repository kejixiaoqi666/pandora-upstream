package repo

// 看板与营收报表用的流量聚合：只读两张小时汇总与上报留档，不扫原始条目。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// TrafficByNodeRow 是窗口内按节点汇总的流量一行（节点名属 node，由调用方另取）。
type TrafficByNodeRow struct {
	NodeID      uuid.UUID `gorm:"column:node_id"`
	Upload      int64     `gorm:"column:upload"`
	Download    int64     `gorm:"column:download"`
	ActiveHours int64     `gorm:"column:active_hours"`
	Cells       int64     `gorm:"column:cells"`
	LastAt      time.Time `gorm:"column:last_at"`
}

// TrafficByNode 一条 SQL 汇总 hour_start 落在 [from, to) 的节点流量（仅上下行合计 > 0）。
func (r *Repo) TrafficByNode(ctx context.Context, from, to time.Time) ([]TrafficByNodeRow, error) {
	var out []TrafficByNodeRow
	err := r.d.Conn(ctx).Raw(`
WITH h AS (
  SELECT node_id,
         sum(upload_bytes)::bigint AS upload, sum(download_bytes)::bigint AS download,
         count(*) FILTER (WHERE upload_bytes + download_bytes > 0) AS active_hours,
         max(updated_at) FILTER (WHERE upload_bytes + download_bytes > 0) AS last_at
    FROM node_traffic_hourly
   WHERE hour_start >= ? AND hour_start < ?
   GROUP BY node_id
), c AS (
  SELECT node_id, count(*) AS cells
    FROM node_user_traffic_hourly
   WHERE hour_start >= ? AND hour_start < ? AND upload_bytes + download_bytes > 0
   GROUP BY node_id
)
SELECT h.node_id, h.upload, h.download, h.active_hours, coalesce(c.cells, 0) AS cells, h.last_at
  FROM h LEFT JOIN c ON c.node_id = h.node_id
 WHERE h.upload + h.download > 0`, from, to, from, to).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	return out, nil
}

// TrafficBySubscriptionRow 是窗口内按订阅汇总的入账流量一行。
type TrafficBySubscriptionRow struct {
	SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	Upload         int64     `gorm:"column:upload"`
	Download       int64     `gorm:"column:download"`
	Cells          int64     `gorm:"column:cells"`
	LastAt         time.Time `gorm:"column:last_at"`
}

// OldestUserTrafficHour 是节点 × 订阅流量里最早的桶起点（走主键的首列）；表空时 ok=false。
func (r *Repo) OldestUserTrafficHour(ctx context.Context) (time.Time, bool, error) {
	var t *time.Time
	if err := r.d.Conn(ctx).Raw(`SELECT min(hour_start) FROM node_user_traffic_hourly`).Scan(&t).Error; err != nil || t == nil {
		return time.Time{}, false, err
	}
	return *t, true, nil
}

// TrafficBySubscription 一条 SQL 汇总 hour_start 落在 [from, to) 的订阅流量（仅合计 > 0）。
func (r *Repo) TrafficBySubscription(ctx context.Context, from, to time.Time) ([]TrafficBySubscriptionRow, error) {
	var out []TrafficBySubscriptionRow
	err := r.d.Conn(ctx).Raw(`
SELECT subscription_id,
       sum(upload_bytes)::bigint AS upload, sum(download_bytes)::bigint AS download,
       count(*) FILTER (WHERE upload_bytes + download_bytes > 0) AS cells,
       max(updated_at) FILTER (WHERE upload_bytes + download_bytes > 0) AS last_at
  FROM node_user_traffic_hourly
 WHERE hour_start >= ? AND hour_start < ?
 GROUP BY subscription_id
HAVING sum(upload_bytes + download_bytes) > 0`, from, to).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	return out, nil
}

// TrafficQualityRow 是窗口内流量上报质量计数一行。
type TrafficQualityRow struct {
	InvalidReports int64 `gorm:"column:invalid_reports"`
	InvalidEntries int64 `gorm:"column:invalid_entries"`
}

// TrafficQuality 一条 SQL 统计 received_at 落在 [from, to) 的上报留档质量计数。
func (r *Repo) TrafficQuality(ctx context.Context, from, to time.Time) (TrafficQualityRow, error) {
	var out TrafficQualityRow
	err := r.d.Conn(ctx).Raw(`
SELECT count(*) FILTER (WHERE invalid_count > 0) AS invalid_reports,
       coalesce(sum(invalid_count), 0)::bigint AS invalid_entries
  FROM node_traffic_reports
 WHERE received_at >= ? AND received_at < ?`, from, to).Scan(&out).Error
	if err != nil {
		return TrafficQualityRow{}, err
	}
	return out, nil
}

// NodeTrafficRow 是一个节点在窗口内的上下行合计。
type NodeTrafficRow struct {
	NodeID uuid.UUID `gorm:"column:node_id"`
	Bytes  int64     `gorm:"column:bytes"`
}

// NodeTrafficSince 一条 SQL 取这些节点桶起点不早于 since 的上下行合计，只读 node_traffic_hourly（走主键 (node_id, hour_start)）；
// 没有行的节点不在结果里。合计饱和到 int64 上限。
func (r *Repo) NodeTrafficSince(ctx context.Context, nodeIDs []uuid.UUID, since time.Time) ([]NodeTrafficRow, error) {
	var out []NodeTrafficRow
	err := r.d.Conn(ctx).Raw(`SELECT node_id, LEAST(sum(upload_bytes::numeric + download_bytes), 9223372036854775807)::bigint AS bytes
  FROM node_traffic_hourly WHERE node_id IN ? AND hour_start >= ? GROUP BY node_id`, nodeIDs, since).Scan(&out).Error
	return out, err
}
