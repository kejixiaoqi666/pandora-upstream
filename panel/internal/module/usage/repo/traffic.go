package repo

// 流量上报入账：留档与两张小时汇总。只给 service 的 RecordTraffic 用，都在调用方（node 的 IngestTraffic）的事务里执行。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// TrafficReportRow 是一份要留档的流量上报。
type TrafficReportRow struct {
	ServerID      uuid.UUID
	ReportID      string
	ReceivedAt    time.Time
	EntriesJSON   string // JSON 数组
	ContentSHA256 string // 小写 hex（64 字符）
	EntryCount    int
	UploadBytes   int64
	DownloadBytes int64
	InvalidCount  int
	UnlistedCount int
}

// NodeHourAdd 是节点小时汇总的一项增量（JSON 标签给 jsonb_to_recordset 用）。
type NodeHourAdd struct {
	NodeID   uuid.UUID `json:"node_id"`
	Upload   int64     `json:"upload"`
	Download int64     `json:"download"`
	Billed   int64     `json:"billed"`
}

// UserHourAdd 是节点 × 订阅小时汇总的一项增量。
type UserHourAdd struct {
	NodeID         uuid.UUID `json:"node_id"`
	SubscriptionID uuid.UUID `json:"subscription_id"`
	Upload         int64     `json:"upload"`
	Download       int64     `json:"download"`
	Billed         int64     `json:"billed"`
}

// InsertTrafficReport 记下一份上报的去重键并留档，返回 inserted=true 表示这是第一次见到这个 (服务器, 编号)。
// 去重以 node_traffic_report_keys 为准（它随每天的核心备份走，留档表只备结构）：键已有就什么都不写；
// 键是新的才留档，留档表里万一已有同号的旧行（去重键清得比留档早，只有节点超时限重发才会碰到）也算不是第一次，不扣；
// 这时比的是留档里的摘要（TrafficReportDigest），内容不同判冲突、整笔回滚，新插的键一起撤掉。
// 同一编号的第一份还在别的事务里没提交时，这条语句等它结束再判冲突：并发的两份只有一份入账，对方回滚则本条插入成功。
func (r *Repo) InsertTrafficReport(ctx context.Context, row TrafficReportRow) (bool, error) {
	res := r.d.Conn(ctx).Exec(`
		WITH k AS (
		  INSERT INTO node_traffic_report_keys (server_id, report_id, received_at, content_sha256)
		  VALUES (?, ?, ?, decode(?, 'hex'))
		  ON CONFLICT (server_id, report_id) DO NOTHING
		  RETURNING 1)
		INSERT INTO node_traffic_reports
		  (server_id, report_id, received_at, entries, content_sha256, entry_count,
		   upload_bytes, download_bytes, invalid_count, unlisted_count)
		SELECT ?, ?, ?, ?::jsonb, decode(?, 'hex'), ?, ?, ?, ?, ?
		 WHERE EXISTS (SELECT 1 FROM k)
		ON CONFLICT (server_id, report_id) DO NOTHING`,
		row.ServerID, row.ReportID, row.ReceivedAt, row.ContentSHA256,
		row.ServerID, row.ReportID, row.ReceivedAt, row.EntriesJSON, row.ContentSHA256, row.EntryCount,
		row.UploadBytes, row.DownloadBytes, row.InvalidCount, row.UnlistedCount)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected == 1, nil
}

// TrafficReportDigest 取这个编号原先入账那一份的内容摘要（小写 hex）：留档行在就用留档的，不在（只恢复了核心备份）才用去重键的。
// 去重键过了 3 天被清、留档还在时，InsertTrafficReport 会在同一条语句里先插一条新键，键里是这一次的摘要；
// 拿它比永远相等，内容不同的也会被当成重放，所以留档优先。
func (r *Repo) TrafficReportDigest(ctx context.Context, serverID uuid.UUID, reportID string) (string, bool, error) {
	var rows []struct {
		Digest string `gorm:"column:digest"`
	}
	err := r.d.Conn(ctx).Raw(`SELECT encode(COALESCE(a.content_sha256, k.content_sha256), 'hex') AS digest
		FROM node_traffic_report_keys k
		LEFT JOIN node_traffic_reports a ON a.server_id = k.server_id AND a.report_id = k.report_id
		WHERE k.server_id = ? AND k.report_id = ?`, serverID, reportID).Scan(&rows).Error
	if err != nil {
		return "", false, err
	}
	if len(rows) == 0 {
		return "", false, nil
	}
	return rows[0].Digest, true, nil
}

// trafficHourlySQL 一条语句累加两张小时汇总：节点行按 node_id、用户行按 (node_id, subscription_id) 排序插入，
// 同一服务器的两份上报并发时加锁顺序一致。
var trafficHourlySQL = `
WITH n AS (
  INSERT INTO node_traffic_hourly AS h (node_id, hour_start, upload_bytes, download_bytes, billed_bytes)
  SELECT c.node_id, ?, c.upload, c.download, c.billed
    FROM jsonb_to_recordset(?::jsonb) AS c(node_id uuid, upload bigint, download bigint, billed bigint)
   ORDER BY c.node_id
  ON CONFLICT (node_id, hour_start) DO UPDATE SET
    upload_bytes   = ` + satSumSQL("h.upload_bytes", "EXCLUDED.upload_bytes") + `,
    download_bytes = ` + satSumSQL("h.download_bytes", "EXCLUDED.download_bytes") + `,
    billed_bytes   = ` + satSumSQL("h.billed_bytes", "EXCLUDED.billed_bytes") + `,
    updated_at     = now()
)
INSERT INTO node_user_traffic_hourly AS u (hour_start, node_id, subscription_id, upload_bytes, download_bytes, billed_bytes)
SELECT ?, c.node_id, c.subscription_id, c.upload, c.download, c.billed
  FROM jsonb_to_recordset(?::jsonb) AS c(node_id uuid, subscription_id uuid, upload bigint, download bigint, billed bigint)
 ORDER BY c.node_id, c.subscription_id
ON CONFLICT (hour_start, node_id, subscription_id) DO UPDATE SET
  upload_bytes   = ` + satSumSQL("u.upload_bytes", "EXCLUDED.upload_bytes") + `,
  download_bytes = ` + satSumSQL("u.download_bytes", "EXCLUDED.download_bytes") + `,
  billed_bytes   = ` + satSumSQL("u.billed_bytes", "EXCLUDED.billed_bytes") + `,
  updated_at     = now()`

// AddTrafficHourly 把一份上报累加进节点小时汇总与节点 × 订阅小时汇总（一次往返）。hour 是 UTC 整点。
func (r *Repo) AddTrafficHourly(ctx context.Context, hour time.Time, nodes []NodeHourAdd, users []UserHourAdd) error {
	if len(nodes) == 0 && len(users) == 0 {
		return nil
	}
	nj, err := jsonArray(nodes)
	if err != nil {
		return err
	}
	uj, err := jsonArray(users)
	if err != nil {
		return err
	}
	return r.d.Conn(ctx).Exec(trafficHourlySQL, hour, nj, hour, uj).Error
}
