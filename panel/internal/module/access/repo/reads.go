package repo

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/db"
)

// DailyFilter 是日汇总列表的筛选。NodeUIDs 必填；From、To 是 UTC 日期（YYYY-MM-DD，含两端）；Src 是精确来源地址；Dst 是目标包含匹配。
type DailyFilter struct {
	NodeUIDs []int64
	From, To string
	Src      string
	Dst      string
	Limit    int
	Offset   int
}

// DailyRead 是日汇总的一行。
type DailyRead struct {
	ServerID uuid.UUID `gorm:"column:server_id"`
	NodeUID  int64     `gorm:"column:node_uid"`
	Day      string    `gorm:"column:day"`
	Src      string    `gorm:"column:src"`
	Inbound  string    `gorm:"column:inbound"`
	Dst      string    `gorm:"column:dst"`
	Port     int       `gorm:"column:port"`
	Network  string    `gorm:"column:network"`
	Conns    int64     `gorm:"column:conns"`
	Fail     int64     `gorm:"column:fail"`
	FirstAt  time.Time `gorm:"column:first_at"`
	LastAt   time.Time `gorm:"column:last_at"`
	// Minutes 是活跃分钟列表（升序的大端 uint16 序号，每个 2 字节）
	Minutes []byte `gorm:"column:minutes"`
}

// GapRead 是一个窗口的缺口说明（按服务器、日期、原因汇总）。
type GapRead struct {
	ServerID uuid.UUID `gorm:"column:server_id"`
	Day      string    `gorm:"column:day"`
	Reason   string    `gorm:"column:reason"`
	Windows  int64     `gorm:"column:windows"`
	Lost     int64     `gorm:"column:lost"`
}

func (r *Repo) dailyWhere(f DailyFilter) (string, []any) {
	where := `d.node_uid IN ? AND d.day BETWEEN ?::date AND ?::date`
	args := []any{f.NodeUIDs, f.From, f.To}
	if f.Src != "" {
		where += ` AND d.src = ?::inet`
		args = append(args, f.Src)
	}
	if f.Dst != "" {
		where += ` AND d.dst ILIKE ? ESCAPE '\'`
		args = append(args, db.ContainsPattern(f.Dst))
	}
	return where, args
}

// ListDaily 读这些节点用户号的日汇总，新的在前；返回满足条件的总行数。
func (r *Repo) ListDaily(ctx context.Context, f DailyFilter) ([]DailyRead, int64, error) {
	where, args := r.dailyWhere(f)
	var total int64
	if err := r.d.Conn(ctx).Raw(`SELECT count(*) FROM access_daily d WHERE `+where, args...).Scan(&total).Error; err != nil {
		return nil, 0, err
	}
	// 先在日汇总上取出这一页，再连字典表换回服务器与入站（一页至多 200 行）。
	var rows []DailyRead
	err := r.d.Conn(ctx).Raw(`
		SELECT o.server_id, p.node_uid, p.day::text AS day, host(p.src) AS src, o.inbound, p.dst, p.port,
		       CASE WHEN p.udp THEN 'udp' ELSE 'tcp' END AS network, p.conns, p.fail, p.first_at, p.last_at, p.minutes
		  FROM (SELECT d.* FROM access_daily d WHERE `+where+`
		         ORDER BY d.day DESC, d.last_at DESC, d.node_uid, d.dst COLLATE "C", d.port
		         LIMIT ? OFFSET ?) p
		  JOIN access_origins o ON o.id = p.origin_id
		 ORDER BY p.day DESC, p.last_at DESC, p.node_uid, p.dst COLLATE "C", p.port`, append(args, f.Limit, f.Offset)...).Scan(&rows).Error
	return rows, total, err
}

// GapsForUser 读这些节点用户号在时间范围内用过的服务器上的缺口：这些服务器上哪几天记录不完整。
func (r *Repo) GapsForUser(ctx context.Context, nodeUIDs []int64, from, to string) ([]GapRead, error) {
	var rows []GapRead
	err := r.d.Conn(ctx).Raw(`
		WITH s AS (
		  SELECT DISTINCT o.server_id
		    FROM (SELECT origin_id FROM access_daily WHERE node_uid IN ? AND day BETWEEN ?::date AND ?::date
		          UNION
		          SELECT unnest(origin_ids) FROM access_packed_daily WHERE node_uid IN ? AND day BETWEEN ?::date AND ?::date) d(origin_id)
		    JOIN access_origins o ON o.id = d.origin_id
		)
		SELECT g.server_id, ((g.window_end - interval '1 microsecond') AT TIME ZONE 'UTC')::date::text AS day, g.reason, count(*) AS windows, sum(g.lost)::bigint AS lost
		  FROM access_gaps g JOIN s USING (server_id)
		 WHERE ((g.window_end - interval '1 microsecond') AT TIME ZONE 'UTC')::date BETWEEN ?::date AND ?::date
		 GROUP BY g.server_id, 2, g.reason
		 ORDER BY 2 DESC, g.server_id, g.reason`, nodeUIDs, from, to, nodeUIDs, from, to, from, to).Scan(&rows).Error
	return rows, err
}
