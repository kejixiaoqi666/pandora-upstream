package repo

import (
	"context"
	"time"
)

// TraceClientRow 是拉取日志按客户端家族、返回结果或订阅类型汇总的一行：Dim 为 family 时 Key 是 ua_family，为 result 时是 result，为 kind 时是 reseller / retail。
type TraceClientRow struct {
	Dim      string `gorm:"column:dim"`
	Key      string `gorm:"column:key"`
	Fetches  int    `gorm:"column:fetches"`
	Failures int    `gorm:"column:failures"`
	IPs      int    `gorm:"column:ips"`
	Accounts int    `gorm:"column:accounts"`
}

// TraceClients 把时间窗内的拉取日志按客户端家族、按返回结果各汇总一次（一次扫描，GROUPING SETS），不同来源与账号数各自去重。
func (r *Repo) TraceClients(ctx context.Context, since time.Time) ([]TraceClientRow, error) {
	var rows []TraceClientRow
	err := r.d.Conn(ctx).Raw(`
		SELECT CASE WHEN GROUPING(f.ua_family) = 0 THEN 'family' WHEN GROUPING(f.result) = 0 THEN 'result' ELSE 'kind' END AS dim,
		       CASE WHEN GROUPING(f.ua_family) = 0 THEN f.ua_family WHEN GROUPING(f.result) = 0 THEN f.result
		            WHEN COALESCE(s.reseller, false) THEN 'reseller' ELSE 'retail' END AS key,
		       count(*)::int AS fetches,
		       (count(*) FILTER (WHERE f.result <> 'ok'))::int AS failures,
		       count(DISTINCT f.ip_hash)::int AS ips,
		       count(DISTINCT c.user_id)::int AS accounts
		  FROM subscription_fetch_log f
		  LEFT JOIN subscription_credentials c ON c.id = f.credential_id
		  LEFT JOIN subscriptions s ON s.id = c.subscription_id
		 WHERE f.fetched_at > ? AND NOT f.ops
		 GROUP BY GROUPING SETS ((f.ua_family), (f.result), (COALESCE(s.reseller, false)))
		 ORDER BY dim, fetches DESC, key`, since).Scan(&rows).Error
	if err != nil {
		return nil, mapErr(err)
	}
	if rows == nil {
		return []TraceClientRow{}, nil
	}
	return rows, nil
}
