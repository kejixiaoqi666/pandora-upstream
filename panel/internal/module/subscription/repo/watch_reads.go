package repo

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// 本文件是观察组（security 模块）读订阅事实的三条窄 SQL（由 subscription/service/watch_reads.go 调）：
// 时间窗内成功拉过订阅的订阅、按订阅号查、按 id 查。

// WatchSubRec 是一份订阅的事实；窗口查询额外填拉取次数、不同来源 IP 数与首末拉取时刻。
type WatchSubRec struct {
	SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	UserID         uuid.UUID `gorm:"column:user_id"`
	UID            int64     `gorm:"column:node_uid"`
	Reseller       bool      `gorm:"column:reseller"`
	Pulls          int       `gorm:"column:pulls"`
	IPs            int       `gorm:"column:ips"`
	FirstAt        time.Time `gorm:"column:first_at"`
	LastAt         time.Time `gorm:"column:last_at"`
}

// PulledSubscriptions 列出 [from, to) 内成功拉过订阅（不含运维行）的订阅，拉取次数多的在前，最多 limit 份。
func (r *Repo) PulledSubscriptions(ctx context.Context, from, to time.Time, limit int) ([]WatchSubRec, error) {
	var rows []WatchSubRec
	err := r.d.Conn(ctx).Raw(`
SELECT s.id AS subscription_id, s.user_id, s.node_uid, s.reseller,
       count(*)::int AS pulls, count(DISTINCT f.ip_hash)::int AS ips,
       min(f.fetched_at) AS first_at, max(f.fetched_at) AS last_at
  FROM subscription_fetch_log f
  JOIN subscriptions s ON s.id = f.subscription_id
 WHERE f.fetched_at >= ? AND f.fetched_at < ? AND f.result = 'ok' AND NOT f.ops
 GROUP BY s.id
 ORDER BY pulls DESC, s.node_uid
 LIMIT ?`, from, to, limit).Scan(&rows).Error
	return rows, mapErr(err)
}

// SubscriptionsByUID 按订阅号（node_uid 或宽限的 grace_node_uid）取订阅事实，UID 是查的那个号；没找到的不返回。
func (r *Repo) SubscriptionsByUID(ctx context.Context, uids []int64) ([]WatchSubRec, error) {
	var rows []WatchSubRec
	if len(uids) == 0 {
		return rows, nil
	}
	err := r.d.Conn(ctx).Raw(`
		SELECT id AS subscription_id, user_id, node_uid, reseller FROM subscriptions WHERE node_uid IN ?
		UNION ALL
		SELECT s.id, s.user_id, g.grace_node_uid, s.reseller
		  FROM subscription_proxy_graces g JOIN subscriptions s ON s.id = g.subscription_id
		 WHERE g.grace_node_uid IN ?`, uids, uids).Scan(&rows).Error
	return rows, mapErr(err)
}

// SubscriptionsByID 按 id 取订阅事实；没找到的不返回。
func (r *Repo) SubscriptionsByID(ctx context.Context, ids []uuid.UUID) ([]WatchSubRec, error) {
	var rows []WatchSubRec
	if len(ids) == 0 {
		return rows, nil
	}
	err := r.d.Conn(ctx).Raw(`SELECT id AS subscription_id, user_id, node_uid, reseller FROM subscriptions WHERE id IN ?`, ids).Scan(&rows).Error
	return rows, mapErr(err)
}
