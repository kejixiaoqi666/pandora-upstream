package repo

// 扫描关联的来源：节点防御小时汇总里近期出现过扫描类场景的来源（给 usage 的行为规则事实反查在线历史）。

import (
	"context"
	"time"
)

// ScannerSource 是节点防御层近 N 天看到过扫描类信号的来源（来源键：IPv4 地址或 IPv6 /64 前缀地址）。
type ScannerSource struct {
	Source    string    `gorm:"column:source"`
	Events    int64     `gorm:"column:events"`
	Scenarios string    `gorm:"column:scenarios"`
	LastSeen  time.Time `gorm:"column:last_seen"`
}

// ScannerSources 取 since 以来出现过 scenarios 里任一扫描类场景、累计事件不少于 atLeast 的来源。
// 不排除认证成功过的来源：「既扫节点又用节点」正是要找的线索。
func (r *Repo) ScannerSources(ctx context.Context, since time.Time, scenarios []int16, atLeast int, limit int) ([]ScannerSource, error) {
	var out []ScannerSource
	err := r.d.Conn(ctx).Raw(`
		SELECT host(source) AS source, sum(event_count)::bigint AS events,
		       array_to_string(array_agg(DISTINCT scenario ORDER BY scenario), $$,$$) AS scenarios,
		       max(hour_start) + interval $$1 hour$$ AS last_seen
		  FROM node_defense_hourly
		 WHERE hour_start >= ? AND scenario IN ?
		 GROUP BY host(source)
		HAVING sum(event_count) >= ?
		 ORDER BY sum(event_count) DESC
		 LIMIT ?`, since, scenarios, atLeast, limit).Scan(&out).Error
	return out, err
}
