package repo

import (
	"context"
	"strings"
	"time"
)

// DeliveryBacklogRow 是投递队列积压的一条 SQL 聚合结果。
type DeliveryBacklogRow struct {
	Ready          int64      `gorm:"column:ready"`
	ReadyRetry     int64      `gorm:"column:ready_retry"`
	Scheduled      int64      `gorm:"column:scheduled"`
	ScheduledRetry int64      `gorm:"column:scheduled_retry"`
	Failed         int64      `gorm:"column:failed"`
	Suppressed     int64      `gorm:"column:suppressed"`
	OldestReadyAt  *time.Time `gorm:"column:oldest_ready_at"`
	LastSentAt     *time.Time `gorm:"column:last_sent_at"`
}

// ChannelDeliveryCountsRow 是按渠道的排队、重试与失败计数，加非营销投递的等待与送达耗时。
type ChannelDeliveryCountsRow struct {
	Channel        string     `gorm:"column:channel"`
	Queued         int64      `gorm:"column:queued"`
	Retrying       int64      `gorm:"column:retrying"`
	Failed         int64      `gorm:"column:failed"`
	Failed24h      int64      `gorm:"column:failed_24h"`
	Sent24h        int64      `gorm:"column:sent_24h"`
	OldestQueuedAt *time.Time `gorm:"column:oldest_queued_at"`
	SentP50Sec     *float64   `gorm:"column:sent_p50_sec"`
	SentP95Sec     *float64   `gorm:"column:sent_p95_sec"`
}

// DeliveryBacklog 一条 SQL 统计 notification_deliveries 积压与终态累计；now 为「到期」判定点。
func (r *Repo) DeliveryBacklog(ctx context.Context, now time.Time) (DeliveryBacklogRow, error) {
	var out DeliveryBacklogRow
	err := r.d.Conn(ctx).Raw(`
		WITH c AS (SELECT ?::timestamptz AS now_at)
		SELECT count(*) FILTER (WHERE d.status = 'queued' AND d.next_retry_at <= c.now_at) AS ready,
		       count(*) FILTER (WHERE d.status = 'queued' AND d.next_retry_at <= c.now_at AND d.attempts > 0) AS ready_retry,
		       count(*) FILTER (WHERE d.status = 'queued' AND d.next_retry_at > c.now_at) AS scheduled,
		       count(*) FILTER (WHERE d.status = 'queued' AND d.next_retry_at > c.now_at AND d.attempts > 0) AS scheduled_retry,
		       count(*) FILTER (WHERE d.status = 'failed') AS failed,
		       count(*) FILTER (WHERE d.status = 'suppressed') AS suppressed,
		       min(d.next_retry_at) FILTER (WHERE d.status = 'queued' AND d.next_retry_at <= c.now_at) AS oldest_ready_at,
		       max(d.sent_at) FILTER (WHERE d.status = 'sent') AS last_sent_at
		  FROM c LEFT JOIN notification_deliveries d ON true
		 GROUP BY c.now_at`, now).Scan(&out).Error
	if err != nil {
		return DeliveryBacklogRow{}, err
	}
	return out, nil
}

// DeliveryCountsByChannel 一条 SQL 按 channel 分组计数；无投递的渠道不在结果里。
// 等待与耗时只看非营销模板（marketing 是营销模板代号，群发排在最后发，等得久是设计）：最老一条还在排队的建于何时，
// since 之后建、已送达的「建到送达」秒数 p50 / p95；failed_24h、sent_24h 只数 since 之后建的（不分模板）。
func (r *Repo) DeliveryCountsByChannel(ctx context.Context, since time.Time, marketing []string) ([]ChannelDeliveryCountsRow, error) {
	var out []ChannelDeliveryCountsRow
	err := r.d.Conn(ctx).Raw(`
		WITH p AS (SELECT ?::timestamptz AS since, CAST(? AS text[]) AS mk)
		SELECT d.channel,
		       count(*) FILTER (WHERE d.status = 'queued') AS queued,
		       count(*) FILTER (WHERE d.status = 'queued' AND d.attempts > 0) AS retrying,
		       count(*) FILTER (WHERE d.status = 'failed') AS failed,
		       count(*) FILTER (WHERE d.status = 'failed' AND d.created_at >= p.since) AS failed_24h,
		       count(*) FILTER (WHERE d.status = 'sent' AND d.created_at >= p.since) AS sent_24h,
		       min(d.created_at) FILTER (WHERE d.status = 'queued' AND d.template_code <> ALL(p.mk)) AS oldest_queued_at,
		       percentile_cont(0.5) WITHIN GROUP (ORDER BY extract(epoch FROM d.sent_at - d.created_at))
		         FILTER (WHERE d.status = 'sent' AND d.created_at >= p.since AND d.template_code <> ALL(p.mk)) AS sent_p50_sec,
		       percentile_cont(0.95) WITHIN GROUP (ORDER BY extract(epoch FROM d.sent_at - d.created_at))
		         FILTER (WHERE d.status = 'sent' AND d.created_at >= p.since AND d.template_code <> ALL(p.mk)) AS sent_p95_sec
		  FROM notification_deliveries d CROSS JOIN p
		 GROUP BY d.channel`, since, "{"+strings.Join(marketing, ",")+"}").Scan(&out).Error
	if err != nil {
		return nil, err
	}
	return out, nil
}
