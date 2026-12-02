package repo

import (
	"context"
	"time"
)

// HitCount 是按某一列（来源 IP 或令牌哈希）聚合的命中条数与最近一次。
type HitCount struct {
	Key  string    `gorm:"column:key"`
	N    int64     `gorm:"column:n"`
	Last time.Time `gorm:"column:last"`
}

// TopHitIPs 取 since 之后命中最多的来源 IP，一条 SQL（走 guard_events_at_idx 取窗口，事件按一分钟去重过，量有限）。
func (r *Repo) TopHitIPs(ctx context.Context, since time.Time, verdicts []string, limit int) ([]HitCount, error) {
	var rows []HitCount
	err := r.d.Conn(ctx).Raw(`
		SELECT ip AS key, count(*) AS n, max(at) AS last
		  FROM guard_events
		 WHERE at >= ? AND verdict IN ? AND ip <> ''
               AND ip !~* '^(127\.|::1$|::ffff:127\.|0:0:0:0:0:0:0:1$)'
		 GROUP BY ip
		 ORDER BY n DESC, last DESC
		 LIMIT ?`, since, verdicts, limit).Scan(&rows).Error
	return rows, err
}

// TopHitTokens 取 since 之后命中最多的令牌哈希，一条 SQL；调用方再按令牌认主人、并到账号上。
func (r *Repo) TopHitTokens(ctx context.Context, since time.Time, verdicts []string, limit int) ([]HitCount, error) {
	var rows []HitCount
	err := r.d.Conn(ctx).Raw(`
		SELECT token_hash AS key, count(*) AS n, max(at) AS last
		  FROM guard_events
		 WHERE at >= ? AND verdict IN ? AND token_hash <> ''
		 GROUP BY token_hash
		 ORDER BY n DESC, last DESC
		 LIMIT ?`, since, verdicts, limit).Scan(&rows).Error
	return rows, err
}
