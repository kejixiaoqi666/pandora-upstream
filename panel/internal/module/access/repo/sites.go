package repo

import (
	"context"
	"encoding/json"
	"time"
)

// SiteRow 是一天里一个网站的访问订阅数。
type SiteRow struct {
	Site  string `json:"site" gorm:"column:site"`
	Users int64  `json:"users" gorm:"column:users"`
}

// EachVisit 逐行读 [from, to) 里连通过的（节点用户号, 目标），同一个用户号的行挨在一起，同一目标可能重复。
// 逐行表按窗口结束的 UTC 日归档，from、to 之间有过活动的行都落在两端所在的 UTC 日之内。要在事务里调（语句超时只对本事务放宽）。
func (r *Repo) EachVisit(ctx context.Context, from, to time.Time, fn func(uid int64, dst string)) (err error) {
	conn := r.d.Conn(ctx)
	if err := conn.Exec(`SET LOCAL statement_timeout = '5min'`).Error; err != nil {
		return err
	}
	rows, err := conn.Raw(`
		SELECT node_uid, dst FROM access_daily
		 WHERE day BETWEEN ?::date AND ?::date AND first_at < ? AND last_at >= ? AND fail < conns
		 ORDER BY node_uid`,
		from.UTC().Format(dayLayout), to.UTC().Format(dayLayout), to, from).Rows()
	if err != nil {
		return err
	}
	defer func() {
		if cerr := rows.Close(); err == nil {
			err = cerr
		}
	}()
	for rows.Next() {
		var uid int64
		var dst string
		if err := rows.Scan(&uid, &dst); err != nil {
			return err
		}
		fn(uid, dst)
	}
	return rows.Err()
}

// ReplaceSiteDay 整份替换一天的网站汇总；dayUsers 是这一天有访问记录的订阅总数。
func (r *Repo) ReplaceSiteDay(ctx context.Context, day string, dayUsers int64, sites []SiteRow) error {
	if err := r.d.Conn(ctx).Exec(`DELETE FROM access_site_daily WHERE day = ?::date`, day).Error; err != nil {
		return err
	}
	if len(sites) == 0 {
		return nil
	}
	raw, err := json.Marshal(sites)
	if err != nil {
		return err
	}
	return r.d.Conn(ctx).Exec(`
		INSERT INTO access_site_daily (day, site, users, day_users)
		SELECT ?::date, s.site, s.users, ? FROM jsonb_to_recordset(?::jsonb) AS s(site text, users integer)`,
		day, dayUsers, string(raw)).Error
}

// TopSites 读 [from, to]（日期，含两端）里按天相加的访问订阅数最多的网站。
func (r *Repo) TopSites(ctx context.Context, from, to string, limit int) ([]SiteRow, error) {
	var out []SiteRow
	err := r.d.Conn(ctx).Raw(`
		SELECT site, sum(users)::bigint AS users FROM access_site_daily
		 WHERE day BETWEEN ?::date AND ?::date
		 GROUP BY site ORDER BY users DESC, site LIMIT ?`, from, to, limit).Scan(&out).Error
	return out, err
}

// SiteDayUsers 是 [from, to] 里每天有访问记录的订阅数之和。
func (r *Repo) SiteDayUsers(ctx context.Context, from, to string) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw(`
		SELECT coalesce(sum(day_users), 0)::bigint
		  FROM (SELECT DISTINCT day, day_users FROM access_site_daily WHERE day BETWEEN ?::date AND ?::date) d`, from, to).Scan(&n).Error
	return n, err
}

// OldestSiteDay 是最早一天网站汇总的日期（YYYY-MM-DD），没有为空串。
func (r *Repo) OldestSiteDay(ctx context.Context) (string, error) {
	var day string
	err := r.d.Conn(ctx).Raw(`SELECT coalesce(min(day)::text, '') FROM access_site_daily`).Scan(&day).Error
	return day, err
}

// PurgeSites 删网站汇总里日期早于 before 那一天的一批，返回删除行数。
func (r *Repo) PurgeSites(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM access_site_daily
		 WHERE ctid = ANY (ARRAY(SELECT ctid
		                           FROM access_site_daily
		                          WHERE day < ?::date
		                          ORDER BY day
		                          LIMIT ?))`,
		before.UTC().Format(dayLayout), batch)
	return res.RowsAffected, res.Error
}
