package repo

import (
	"context"
	"time"
)

// 探测路径日汇总（guard_probe_daily）：没匹配任何路由的请求，路径已净化，按 日 × 路径 × 客户端类别 汇总。

// ProbeRow 是 guard_probe_daily 的一行。
type ProbeRow struct {
	Day     time.Time `gorm:"column:day"`
	Path    string    `gorm:"column:path"`
	UAClass string    `gorm:"column:ua_class"`
	Hits    int       `gorm:"column:hits"`
	Sources int       `gorm:"column:sources"`
	FirstAt time.Time `gorm:"column:first_at"`
	LastAt  time.Time `gorm:"column:last_at"`
}

const probeDayLayout = "2006-01-02"

// ProbeKeysOfDay 取某一天已有的 (路径, 类别) 键，服务据此限制当天新增的行数。
func (r *Repo) ProbeKeysOfDay(ctx context.Context, day time.Time) (map[[2]string]struct{}, error) {
	var rows []struct {
		Path    string `gorm:"column:path"`
		UAClass string `gorm:"column:ua_class"`
	}
	err := r.d.Conn(ctx).Raw(`SELECT path, ua_class FROM guard_probe_daily WHERE day = ?::date`, day.Format(probeDayLayout)).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[[2]string]struct{}, len(rows))
	for _, x := range rows {
		out[[2]string{x.Path, x.UAClass}] = struct{}{}
	}
	return out, nil
}

// UpsertProbes 累加一批探测行：次数相加，不同来源数取较大者（来源数是 Redis 估算的当天累计值），首次取较早、最近取较晚。
func (r *Repo) UpsertProbes(ctx context.Context, rows []ProbeRow) error {
	for _, p := range rows {
		err := r.d.Conn(ctx).Exec(`
			INSERT INTO guard_probe_daily AS g (day, path, ua_class, hits, sources, first_at, last_at)
			VALUES (?::date, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (day, path, ua_class) DO UPDATE
			   SET hits = g.hits + EXCLUDED.hits,
			       sources = GREATEST(g.sources, EXCLUDED.sources),
			       first_at = LEAST(g.first_at, EXCLUDED.first_at),
			       last_at = GREATEST(g.last_at, EXCLUDED.last_at)`,
			p.Day.Format(probeDayLayout), p.Path, p.UAClass, p.Hits, p.Sources, p.FirstAt, p.LastAt).Error
		if err != nil {
			return err
		}
	}
	return nil
}

// ProbeSum 是一个净化后路径在窗口内的合计。
type ProbeSum struct {
	Path    string    `gorm:"column:path"`
	Hits    int64     `gorm:"column:hits"`
	Sources int       `gorm:"column:sources"`
	Classes string    `gorm:"column:classes"` // 形如 curl:12,browser:3，按次数从多到少
	LastAt  time.Time `gorm:"column:last_at"`
}

// ProbeSums 取 sinceDay 以来按路径合计的前 limit 条（次数从多到少）。不同来源数取每天的最大值之和的上界不可靠，这里取单日最大值。
func (r *Repo) ProbeSums(ctx context.Context, sinceDay time.Time, limit int) ([]ProbeSum, error) {
	var out []ProbeSum
	err := r.d.Conn(ctx).Raw(`
		SELECT path, sum(hits)::bigint AS hits, max(sources) AS sources, max(last_at) AS last_at,
		       (SELECT string_agg(c.ua_class || $$:$$ || c.n, $$,$$ ORDER BY c.n DESC, c.ua_class)
		          FROM (SELECT ua_class, sum(hits) AS n FROM guard_probe_daily x
		                 WHERE x.path = g.path AND x.day >= ?::date GROUP BY ua_class) c) AS classes
		  FROM guard_probe_daily g
		 WHERE day >= ?::date
		 GROUP BY path
		 ORDER BY sum(hits) DESC, path
		 LIMIT ?`, sinceDay.Format(probeDayLayout), sinceDay.Format(probeDayLayout), limit).Scan(&out).Error
	return out, err
}

// ProbeClassSum 是一个客户端类别在窗口内的合计。
type ProbeClassSum struct {
	UAClass string `gorm:"column:ua_class"`
	Hits    int64  `gorm:"column:hits"`
}

// ProbeClassSums 取 sinceDay 以来按客户端类别合计，次数从多到少。
func (r *Repo) ProbeClassSums(ctx context.Context, sinceDay time.Time) ([]ProbeClassSum, error) {
	var out []ProbeClassSum
	err := r.d.Conn(ctx).Raw(`
		SELECT ua_class, sum(hits)::bigint AS hits FROM guard_probe_daily
		 WHERE day >= ?::date GROUP BY ua_class ORDER BY sum(hits) DESC, ua_class`, sinceDay.Format(probeDayLayout)).Scan(&out).Error
	return out, err
}

// PurgeProbes 删 day 早于 before 的探测行。
func (r *Repo) PurgeProbes(ctx context.Context, before time.Time) (int64, error) {
	res := r.d.Conn(ctx).Exec(`DELETE FROM guard_probe_daily WHERE day < ?::date`, before.Format(probeDayLayout))
	return res.RowsAffected, res.Error
}
