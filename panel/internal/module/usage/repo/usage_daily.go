package repo

// 在线设备的每日历史（node_usage_daily）：入账、保留期清理，以及给防御画像和行为规则用的只读查询。
// 设备键只有 HMAC 摘要，查询都按摘要比对，不接触明文地址。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

const dayLayout = "2006-01-02"

// UpsertUsageDaily 记一批当天的在线设备。已有行只在 last_seen_at 落后超过 refreshAfter 才刷新并让 hits 加一，
// 和 UpsertAliveIPs 同一个节奏（节点每分钟报一次，不逐次重写）。排序方式同 UpsertAliveIPs，并发上报加锁顺序一致。
func (r *Repo) UpsertUsageDaily(ctx context.Context, day, seenAt time.Time, refreshAfter time.Duration, rows []AliveRow) error {
	if len(rows) == 0 {
		return nil
	}
	j, err := jsonArray(rows)
	if err != nil {
		return err
	}
	cutoff := seenAt.Add(-refreshAfter)
	return r.d.Conn(ctx).Exec(`
		INSERT INTO node_usage_daily AS u (day, node_id, subscription_id, ip_hash, first_seen_at, last_seen_at, source_kind)
		SELECT ?::date, c.node_id, c.subscription_id, decode(c.ip_hash, 'hex'), ?::timestamptz, ?::timestamptz, coalesce(nullif(c.source_kind, ''), 'unknown')
		  FROM jsonb_to_recordset(?::jsonb) AS c(node_id uuid, subscription_id uuid, ip_hash text, source_kind text)
		 ORDER BY c.node_id, c.subscription_id, c.ip_hash
		ON CONFLICT (day, node_id, subscription_id, ip_hash) DO UPDATE
		   SET last_seen_at = CASE WHEN u.last_seen_at < ? THEN EXCLUDED.last_seen_at ELSE u.last_seen_at END,
		       hits = CASE WHEN u.last_seen_at < ? THEN u.hits + 1 ELSE u.hits END,
		       source_kind = CASE WHEN EXCLUDED.source_kind IN ('own', 'relay') OR u.source_kind = 'unknown' THEN EXCLUDED.source_kind ELSE u.source_kind END
		 WHERE u.last_seen_at < ?
		    OR (EXCLUDED.source_kind IN ('own', 'relay') AND u.source_kind <> EXCLUDED.source_kind)
		    OR (u.source_kind = 'unknown' AND EXCLUDED.source_kind <> 'unknown')`,
		day.Format(dayLayout), seenAt, seenAt, j, cutoff, cutoff, cutoff).Error
}

// PurgeUsageDaily 删一批 day 早于 before 的每日在线行（最多 batch 行）。
func (r *Repo) PurgeUsageDaily(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM node_usage_daily a
		 USING (SELECT day, node_id, subscription_id, ip_hash
		          FROM node_usage_daily
		         WHERE day < ?::date
		         ORDER BY day
		         LIMIT ?) d
		 WHERE a.day = d.day AND a.node_id = d.node_id AND a.subscription_id = d.subscription_id AND a.ip_hash = d.ip_hash`,
		before.Format(dayLayout), batch)
	return res.RowsAffected, res.Error
}

// UsageHolder 是一个设备键摘要在节点上被某订阅使用的合计（近 N 天）。
type UsageHolder struct {
	SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	IPHash         string    `gorm:"column:ip_hash"`
	Nodes          int       `gorm:"column:nodes"`
	Days           int       `gorm:"column:days"`
	Hits           int       `gorm:"column:hits"`
	First          time.Time `gorm:"column:first_at"`
	Last           time.Time `gorm:"column:last_at"`
}

// UsageHoldersByHash 取一批设备键摘要（小写 hex）在 sinceDay 以来被哪些订阅用过（一条语句，走 ip_hash 索引）。
func (r *Repo) UsageHoldersByHash(ctx context.Context, hashes []string, sinceDay time.Time) ([]UsageHolder, error) {
	if len(hashes) == 0 {
		return nil, nil
	}
	j, err := jsonArray(hashes)
	if err != nil {
		return nil, err
	}
	var out []UsageHolder
	err = r.d.Conn(ctx).Raw(`
		SELECT subscription_id, encode(ip_hash, $$hex$$) AS ip_hash, count(DISTINCT node_id) AS nodes, count(DISTINCT day) AS days,
		       sum(hits)::int AS hits, min(first_seen_at) AS first_at, max(last_seen_at) AS last_at
		  FROM node_usage_daily
		 WHERE ip_hash IN (SELECT decode(h, $$hex$$) FROM jsonb_array_elements_text(?::jsonb) h) AND day >= ?::date
		 GROUP BY subscription_id, ip_hash
		 ORDER BY max(last_seen_at) DESC`, j, sinceDay.Format(dayLayout)).Scan(&out).Error
	return out, err
}

// UsageDayRow 是一个订阅集合一天的在线合计。
type UsageDayRow struct {
	Day     time.Time `gorm:"column:day"`
	Devices int       `gorm:"column:devices"`
	Nodes   int       `gorm:"column:nodes"`
}

// UsageDays 取订阅集合（一个账号可有多个订阅）sinceDay 以来每天的不同设备数与不同节点数。
func (r *Repo) UsageDays(ctx context.Context, subIDs []uuid.UUID, sinceDay time.Time) ([]UsageDayRow, error) {
	if len(subIDs) == 0 {
		return nil, nil
	}
	var out []UsageDayRow
	err := r.d.Conn(ctx).Raw(`
		SELECT day, count(DISTINCT ip_hash) AS devices, count(DISTINCT node_id) AS nodes
		  FROM node_usage_daily
		 WHERE subscription_id IN ? AND day >= ?::date
		 GROUP BY day
		 ORDER BY day`, subIDs, sinceDay.Format(dayLayout)).Scan(&out).Error
	return out, err
}

// UsageNodeRow 是订阅集合在一个节点上的合计（节点名属 node，由调用方另取）。
type UsageNodeRow struct {
	NodeID  uuid.UUID `gorm:"column:node_id"`
	Devices int       `gorm:"column:devices"`
	Days    int       `gorm:"column:days"`
	Last    time.Time `gorm:"column:last_at"`
}

// UsageNodes 取订阅集合 sinceDay 以来在各节点上的不同设备数、活跃天数与最近在线，最近在线的在前。
func (r *Repo) UsageNodes(ctx context.Context, subIDs []uuid.UUID, sinceDay time.Time) ([]UsageNodeRow, error) {
	if len(subIDs) == 0 {
		return nil, nil
	}
	var out []UsageNodeRow
	err := r.d.Conn(ctx).Raw(`
		SELECT node_id, count(DISTINCT ip_hash) AS devices, count(DISTINCT day) AS days, max(last_seen_at) AS last_at
		  FROM node_usage_daily
		 WHERE subscription_id IN ? AND day >= ?::date
		 GROUP BY node_id
		 ORDER BY max(last_seen_at) DESC`, subIDs, sinceDay.Format(dayLayout)).Scan(&out).Error
	return out, err
}

// UsageTrafficRow 是订阅集合一天、一个节点的流量。
type UsageTrafficRow struct {
	Day    time.Time `gorm:"column:day"`
	NodeID uuid.UUID `gorm:"column:node_id"`
	Bytes  int64     `gorm:"column:bytes"`
}

// UsageTraffic 取订阅集合自 since 起每天每节点的实际字节（上行加下行，未乘倍率），按北京时间分天。
func (r *Repo) UsageTraffic(ctx context.Context, subIDs []uuid.UUID, since time.Time) ([]UsageTrafficRow, error) {
	if len(subIDs) == 0 {
		return nil, nil
	}
	var out []UsageTrafficRow
	err := r.d.Conn(ctx).Raw(`
		SELECT (hour_start AT TIME ZONE 'Asia/Shanghai')::date AS day, node_id, sum(upload_bytes + download_bytes)::bigint AS bytes
		  FROM node_user_traffic_hourly
		 WHERE subscription_id IN ? AND hour_start >= ?
		 GROUP BY 1, node_id
		 ORDER BY 1`, subIDs, since).Scan(&out).Error
	return out, err
}

// UsageDeviceCount 是一个订阅一天的不同设备数。
type UsageDeviceCount struct {
	SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	Day            time.Time `gorm:"column:day"`
	Devices        int       `gorm:"column:devices"`
}

// UsageDeviceCounts 取 sinceDay 以来所有订阅每天的不同清洁设备数（排除自家出口、共用中转与机房跃点，只返回不少于 atLeast 的天，规则作业用）。
func (r *Repo) UsageDeviceCounts(ctx context.Context, sinceDay time.Time, atLeast int) ([]UsageDeviceCount, error) {
	var out []UsageDeviceCount
	err := r.d.Conn(ctx).Raw(`
		SELECT subscription_id, day, count(DISTINCT ip_hash) AS devices
		  FROM node_usage_daily
		 WHERE day >= ?::date
		   AND source_kind NOT IN ('own', 'relay', 'datacenter')
		 GROUP BY subscription_id, day
		HAVING count(DISTINCT ip_hash) >= ?`, sinceDay.Format(dayLayout), atLeast).Scan(&out).Error
	return out, err
}

// UsageSharedHash 是一个被多个订阅使用的设备键摘要，展开到每个订阅一行。
type UsageSharedHash struct {
	IPHash         string    `gorm:"column:ip_hash"`
	SubscriptionID uuid.UUID `gorm:"column:subscription_id"`
	Subs           int       `gorm:"column:subs"`
}

// UsageSharedHashes 取 sinceDay 以来被不少于 atLeast 个不同订阅用过的清洁设备键摘要（排除自家出口、共用中转与机房跃点，规则作业用）。
// 先去重成（摘要, 订阅）对再按摘要开窗计数，只扫一遍表；原来先聚合再回连，要扫两遍（线上只读对照：缓冲命中 6.1 万 → 2.4 千，
// 耗时 358 ms → 105 ms，结果 22514 行一致）。
func (r *Repo) UsageSharedHashes(ctx context.Context, sinceDay time.Time, atLeast int) ([]UsageSharedHash, error) {
	var out []UsageSharedHash
	err := r.d.Conn(ctx).Raw(`
		SELECT encode(ip_hash, $$hex$$) AS ip_hash, subscription_id, subs
		  FROM (SELECT ip_hash, subscription_id, count(*) OVER (PARTITION BY ip_hash) AS subs
		          FROM (SELECT DISTINCT ip_hash, subscription_id
		                  FROM node_usage_daily
		                 WHERE day >= ?::date
		                   AND source_kind NOT IN ('own', 'relay', 'datacenter')) p) t
		 WHERE subs >= ?`, sinceDay.Format(dayLayout), atLeast).Scan(&out).Error
	return out, err
}

// KindCountRow 是订阅集合按来源性质汇总的不同设备键摘要数。
type KindCountRow struct {
	SourceKind string `gorm:"column:source_kind"`
	Hashes     int    `gorm:"column:hashes"`
}

// UsageKindBreakdown 取订阅集合 sinceDay 以来各来源性质的不同设备键摘要数。
func (r *Repo) UsageKindBreakdown(ctx context.Context, subIDs []uuid.UUID, sinceDay time.Time) ([]KindCountRow, error) {
	if len(subIDs) == 0 {
		return nil, nil
	}
	var out []KindCountRow
	err := r.d.Conn(ctx).Raw(`
		SELECT source_kind, count(DISTINCT ip_hash)::int AS hashes
		  FROM node_usage_daily
		 WHERE subscription_id IN ? AND day >= ?::date
		 GROUP BY source_kind`, subIDs, sinceDay.Format(dayLayout)).Scan(&out).Error
	return out, err
}
