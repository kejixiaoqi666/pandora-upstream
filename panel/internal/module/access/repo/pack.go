package repo

import (
	"context"
	"encoding/json"
	"time"
)

// PackRow 是 access_daily 的一行（连字典号、不连字典表），旧日打包用。
type PackRow struct {
	OriginID int64     `gorm:"column:origin_id"`
	Src      string    `gorm:"column:src"`
	Dst      string    `gorm:"column:dst"`
	Port     int       `gorm:"column:port"`
	UDP      bool      `gorm:"column:udp"`
	Conns    int64     `gorm:"column:conns"`
	Fail     int64     `gorm:"column:fail"`
	FirstAt  time.Time `gorm:"column:first_at"`
	LastAt   time.Time `gorm:"column:last_at"`
	Minutes  []byte    `gorm:"column:minutes"`
}

// PackedRead 是一个打包块。
type PackedRead struct {
	NodeUID int64  `gorm:"column:node_uid"`
	Day     string `gorm:"column:day"`
	Blob    []byte `gorm:"column:blob"`
}

// OriginRead 是字典表的一行。
type OriginRead struct {
	ID       int64  `gorm:"column:id"`
	ServerID string `gorm:"column:server_id"`
	Inbound  string `gorm:"column:inbound"`
}

// PackableDays 列出日期早于 before（UTC 日期 YYYY-MM-DD）、还有逐行数据的日子，从早到晚。
func (r *Repo) PackableDays(ctx context.Context, before string) ([]string, error) {
	var days []string
	err := r.d.Conn(ctx).Raw(`SELECT DISTINCT day::text FROM access_daily WHERE day < ?::date ORDER BY 1`, before).Scan(&days).Error
	return days, err
}

// PackableUIDs 列出这一天还有逐行数据的节点用户号。
func (r *Repo) PackableUIDs(ctx context.Context, day string) ([]int64, error) {
	var uids []int64
	err := r.d.Conn(ctx).Raw(`SELECT DISTINCT node_uid FROM access_daily WHERE day = ?::date ORDER BY 1`, day).Scan(&uids).Error
	return uids, err
}

// TakeDaily 删掉并取出这个账号这一天的全部逐行数据（一条语句，删的就是取的，并发入账的新行不会被误删）。
func (r *Repo) TakeDaily(ctx context.Context, uid int64, day string) ([]PackRow, error) {
	var rows []PackRow
	err := r.d.Conn(ctx).Raw(`
		DELETE FROM access_daily WHERE node_uid = ? AND day = ?::date
		RETURNING origin_id, host(src) AS src, dst, port, udp, conns, fail, first_at, last_at, minutes`, uid, day).Scan(&rows).Error
	return rows, err
}

// LoadPacked 取并锁住这个账号这一天已有的块；没有返回 nil。
func (r *Repo) LoadPacked(ctx context.Context, uid int64, day string) ([]byte, error) {
	var rows []struct {
		Blob []byte `gorm:"column:blob"`
	}
	if err := r.d.Conn(ctx).Raw(`SELECT blob FROM access_packed_daily WHERE node_uid = ? AND day = ?::date FOR UPDATE`, uid, day).Scan(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return rows[0].Blob, nil
}

// SavePacked 写（或替换）这个账号这一天的块。
func (r *Repo) SavePacked(ctx context.Context, uid int64, day string, n int, originIDs []int64, blob []byte) error {
	raw, err := json.Marshal(originIDs)
	if err != nil {
		return err
	}
	return r.d.Conn(ctx).Exec(`
		INSERT INTO access_packed_daily (node_uid, day, n, origin_ids, blob)
		VALUES (?, ?::date, ?, ARRAY(SELECT jsonb_array_elements_text(?::jsonb)::integer), ?)
		ON CONFLICT (node_uid, day) DO UPDATE SET n = EXCLUDED.n, origin_ids = EXCLUDED.origin_ids, blob = EXCLUDED.blob`,
		uid, day, n, string(raw), blob).Error
}

// PackedInRange 读这些账号在日期范围内的打包块。
func (r *Repo) PackedInRange(ctx context.Context, uids []int64, from, to string) ([]PackedRead, error) {
	var out []PackedRead
	err := r.d.Conn(ctx).Raw(`
		SELECT node_uid, day::text AS day, blob FROM access_packed_daily
		 WHERE node_uid IN ? AND day BETWEEN ?::date AND ?::date`, uids, from, to).Scan(&out).Error
	return out, err
}

// Origins 按字典号读（服务器, 入站）。
func (r *Repo) Origins(ctx context.Context, ids []int64) ([]OriginRead, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []OriginRead
	err := r.d.Conn(ctx).Raw(`SELECT id, server_id::text AS server_id, inbound FROM access_origins WHERE id IN ?`, ids).Scan(&out).Error
	return out, err
}

// PurgePacked 删打包块里日期早于 before 那一天的一批，返回删除行数。
func (r *Repo) PurgePacked(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM access_packed_daily
		 WHERE ctid = ANY (ARRAY(SELECT ctid
		                           FROM access_packed_daily
		                          WHERE day < ?::date
		                          ORDER BY day
		                          LIMIT ?))`,
		before.UTC().Format(dayLayout), batch)
	return res.RowsAffected, res.Error
}
