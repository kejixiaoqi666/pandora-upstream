// Package repo 是 access 模块唯一使用 GORM 的数据访问层：节点访问留证的窗口、日汇总、缺口与记录器健康。
package repo

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/db"
)

// Repo 是 access 相关表的访问入口。
type Repo struct{ d *db.DB }

// New 构造 Repo。
func New(d *db.DB) *Repo { return &Repo{d: d} }

// DailyRow 是写入日汇总的一行（调用方已按键合并，同一键不重复）。
type DailyRow struct {
	NodeUID int64     `json:"node_uid"`
	Day     string    `json:"day"` // UTC 日期 YYYY-MM-DD
	Src     string    `json:"src"`
	Inbound string    `json:"inbound"`
	Dst     string    `json:"dst"`
	Port    int       `json:"port"`
	Network string    `json:"network"`
	Conns   int64     `json:"conns"`
	Fail    int64     `json:"fail"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
	// Minutes 是当天活跃分钟的列表：升序的大端 uint16 序号（0 是 UTC 0 点那一分钟），每个 2 字节；JSON 里是 base64
	Minutes []byte `json:"minutes"`
}

// GapRow 是一条缺口说明。
type GapRow struct {
	Reason string `json:"reason"`
	Lost   int64  `json:"lost"`
}

// StatusRow 是记录器健康的一行。
type StatusRow struct {
	ServerID       uuid.UUID
	ReportedAt     time.Time
	Queued         int64
	LostQueueFull  int64
	LostDisk       int64
	WindowsWritten int64
	WriteErrors    int64
	PendingBuckets int64
}

// InsertWindow 登记一个窗口；已登记过（节点至少一次重发）返回 false，调用方不再入账。
func (r *Repo) InsertWindow(ctx context.Context, serverID uuid.UUID, start, end, received time.Time, buckets int) (bool, error) {
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO access_windows (server_id, window_start, window_end, buckets, received_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (server_id, window_start, window_end) DO NOTHING`,
		serverID, start, end, buckets, received)
	return res.RowsAffected == 1, res.Error
}

// UpsertDaily 把行累加进日汇总：连接数、失败数相加，首末时间取更早、更晚。
func (r *Repo) UpsertDaily(ctx context.Context, serverID uuid.UUID, rows []DailyRow) error {
	if len(rows) == 0 {
		return nil
	}
	seen := map[string]bool{}
	inbounds := make([]string, 0, 4)
	for _, row := range rows {
		if !seen[row.Inbound] {
			seen[row.Inbound] = true
			inbounds = append(inbounds, row.Inbound)
		}
	}
	rawInbounds, err := json.Marshal(inbounds)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	// (服务器, 入站) 在日汇总里只存字典号：先补上还没登记的（已有的不写，也不白耗序列号），下一条语句就能连到。
	if err := r.d.Conn(ctx).Exec(`
		INSERT INTO access_origins (server_id, inbound)
		SELECT ?::uuid, i.inbound
		  FROM jsonb_array_elements_text(?::jsonb) AS i(inbound)
		 WHERE NOT EXISTS (SELECT 1 FROM access_origins o WHERE o.server_id = ?::uuid AND o.inbound = i.inbound)
		ON CONFLICT (server_id, inbound) DO NOTHING`,
		serverID, string(rawInbounds), serverID).Error; err != nil {
		return err
	}
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO access_daily (first_at, last_at, node_uid, conns, fail, day, origin_id, port, udp, src, dst, minutes)
		SELECT c.first_at, c.last_at, c.node_uid, c.conns, c.fail, c.day::date, o.id, c.port, c.network = 'udp', c.src::inet, c.dst, decode(c.minutes, 'base64')
		FROM jsonb_to_recordset(?::jsonb) AS c(node_uid bigint, day text, src text, inbound text, dst text, port int, network text,
		                                       conns bigint, fail bigint, first_at timestamptz, last_at timestamptz, minutes text)
		JOIN access_origins o ON o.server_id = ?::uuid AND o.inbound = c.inbound
		ON CONFLICT (node_uid, day, origin_id, src, dst, port, udp) DO UPDATE SET
		  conns    = access_daily.conns + EXCLUDED.conns,
		  fail     = access_daily.fail + EXCLUDED.fail,
		  first_at = LEAST(access_daily.first_at, EXCLUDED.first_at),
		  last_at  = GREATEST(access_daily.last_at, EXCLUDED.last_at),
		  minutes  = access_minutes_union(access_daily.minutes, EXCLUDED.minutes)`,
		string(raw), serverID)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != int64(len(rows)) {
		// 连不到字典号的行会被 JOIN 悄悄丢掉；留证不许丢，宁可整笔失败让节点重发
		return fmt.Errorf("access: 日汇总应写 %d 行，实际 %d 行", len(rows), res.RowsAffected)
	}
	return nil
}

// InsertGaps 写窗口的缺口说明，一条语句写完；同一 (窗口, 原因) 已有就不动。调用方保证一个窗口里原因不重复、条数有上限。
func (r *Repo) InsertGaps(ctx context.Context, serverID uuid.UUID, start, end time.Time, gaps []GapRow) error {
	if len(gaps) == 0 {
		return nil
	}
	payload, err := json.Marshal(gaps)
	if err != nil {
		return err
	}
	return r.d.Conn(ctx).Exec(`
		INSERT INTO access_gaps (server_id, window_start, window_end, reason, lost)
		SELECT ?, ?, ?, g.reason, g.lost
		  FROM jsonb_to_recordset(?::jsonb) AS g(reason text, lost bigint)
		ON CONFLICT (server_id, window_start, window_end, reason) DO NOTHING`,
		serverID, start, end, string(payload)).Error
}

// UpsertStatus 记下这台服务器最近一份报告带来的记录器健康数。
func (r *Repo) UpsertStatus(ctx context.Context, s StatusRow) error {
	return r.d.Conn(ctx).Exec(`
		INSERT INTO access_status (server_id, reported_at, queued, lost_queue_full, lost_disk, windows_written, write_errors, pending_buckets)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (server_id) DO UPDATE SET
		  reported_at = EXCLUDED.reported_at, queued = EXCLUDED.queued, lost_queue_full = EXCLUDED.lost_queue_full,
		  lost_disk = EXCLUDED.lost_disk, windows_written = EXCLUDED.windows_written,
		  write_errors = EXCLUDED.write_errors, pending_buckets = EXCLUDED.pending_buckets`,
		s.ServerID, s.ReportedAt, s.Queued, s.LostQueueFull, s.LostDisk, s.WindowsWritten, s.WriteErrors, s.PendingBuckets).Error
}

// StatusRows 读全部服务器最近一份报告带来的记录器健康数（每台服务器一行，数据量等于装了留证的服务器数）。
func (r *Repo) StatusRows(ctx context.Context) ([]StatusRow, error) {
	var out []StatusRow
	err := r.d.Conn(ctx).Raw(`
		SELECT server_id, reported_at, queued, lost_queue_full, lost_disk, windows_written, write_errors, pending_buckets
		  FROM access_status`).Scan(&out).Error
	return out, err
}

// RelayRow 是一天里一个自家中转 IP 的汇总：只有连接数、失败数、活跃时间范围与活跃分钟，不带账号、目标、端口。
type RelayRow struct {
	Day     string    `json:"day"` // UTC 日期 YYYY-MM-DD
	Src     string    `json:"src"`
	Conns   int64     `json:"conns"`
	Fail    int64     `json:"fail"`
	FirstAt time.Time `json:"first_at"`
	LastAt  time.Time `json:"last_at"`
	Minutes []byte    `json:"minutes"` // 同 DailyRow.Minutes
}

// UpsertRelay 把自家中转 IP 的日汇总累加进 access_relay_daily（连接数、失败数相加，首末时间取更早、更晚，分钟取并集）。
func (r *Repo) UpsertRelay(ctx context.Context, serverID uuid.UUID, rows []RelayRow) error {
	if len(rows) == 0 {
		return nil
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO access_relay_daily (day, server_id, src, conns, fail, first_at, last_at, minutes)
		SELECT c.day::date, ?::uuid, c.src::inet, c.conns, c.fail, c.first_at, c.last_at, decode(c.minutes, 'base64')
		FROM jsonb_to_recordset(?::jsonb) AS c(day text, src text, conns bigint, fail bigint, first_at timestamptz, last_at timestamptz, minutes text)
		ON CONFLICT (day, server_id, src) DO UPDATE SET
		  conns    = access_relay_daily.conns + EXCLUDED.conns,
		  fail     = access_relay_daily.fail + EXCLUDED.fail,
		  first_at = LEAST(access_relay_daily.first_at, EXCLUDED.first_at),
		  last_at  = GREATEST(access_relay_daily.last_at, EXCLUDED.last_at),
		  minutes  = access_minutes_union(access_relay_daily.minutes, EXCLUDED.minutes)`,
		serverID, string(raw))
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != int64(len(rows)) {
		return fmt.Errorf("access: 中转记录写入 %d 行，应为 %d 行", res.RowsAffected, len(rows))
	}
	return nil
}
