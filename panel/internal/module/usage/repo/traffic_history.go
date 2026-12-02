package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// TrafficBucket 是一份订阅在一个时间桶（一小时，或北京时间一天）里经节点的字节。
type TrafficBucket struct {
	At       time.Time `gorm:"column:at"`
	Upload   int64     `gorm:"column:upload"`
	Download int64     `gorm:"column:download"`
	// Billed 是乘过节点倍率后实际扣进配额的字节
	Billed int64 `gorm:"column:billed"`
}

// SubscriptionTrafficHourly 取一份订阅自 since 起每小时的字节，时间升序。
func (r *Repo) SubscriptionTrafficHourly(ctx context.Context, subID uuid.UUID, since time.Time) ([]TrafficBucket, error) {
	var out []TrafficBucket
	err := r.d.Conn(ctx).Raw(`
		SELECT hour_start AS at, sum(upload_bytes)::bigint AS upload, sum(download_bytes)::bigint AS download, sum(billed_bytes)::bigint AS billed
		  FROM node_user_traffic_hourly
		 WHERE subscription_id = ? AND hour_start >= ?
		 GROUP BY hour_start
		 ORDER BY hour_start`, subID, since).Scan(&out).Error
	return out, err
}

// SubscriptionTrafficDaily 取一份订阅自 since 起按北京时间分天的字节，日期升序（At 是当天零点，只用年月日）。
func (r *Repo) SubscriptionTrafficDaily(ctx context.Context, subID uuid.UUID, since time.Time) ([]TrafficBucket, error) {
	var out []TrafficBucket
	err := r.d.Conn(ctx).Raw(`
		SELECT (hour_start AT TIME ZONE 'Asia/Shanghai')::date AS at, sum(upload_bytes)::bigint AS upload, sum(download_bytes)::bigint AS download, sum(billed_bytes)::bigint AS billed
		  FROM node_user_traffic_hourly
		 WHERE subscription_id = ? AND hour_start >= ?
		 GROUP BY 1
		 ORDER BY 1`, subID, since).Scan(&out).Error
	return out, err
}
