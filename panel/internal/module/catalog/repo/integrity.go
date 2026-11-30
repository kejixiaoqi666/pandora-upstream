package repo

import "context"

// PlanTrafficRow 是一个发布过的套餐的名字与当前版本的流量上限（字节；不限流量为 nil）。
type PlanTrafficRow struct {
	ID           string `gorm:"column:id"`
	Name         string `gorm:"column:name"`
	TrafficBytes *int64 `gorm:"column:traffic_bytes"`
}

// PlanTrafficRows 取全部发布过的套餐（current_version_id 非空）与当前版本里 metric 这一指标的上限，新的在前。
// 套餐是几十行级；每个版本只有一条流量定义（period 随套餐类型），取 max 只为把「没有定义」与「有定义」并成一行。
func (r *Repo) PlanTrafficRows(ctx context.Context, metric string) ([]PlanTrafficRow, error) {
	var out []PlanTrafficRow
	err := r.d.Conn(ctx).Raw(`
		SELECT p.id::text AS id, p.name,
		       (SELECT max(q.limit_value) FROM quota_definitions q
		         WHERE q.plan_version_id = p.current_version_id AND q.metric = ?) AS traffic_bytes
		  FROM plans p
		 WHERE p.current_version_id IS NOT NULL
		 ORDER BY p.id DESC`, metric).Scan(&out).Error
	if err != nil {
		return nil, mapErr(err)
	}
	return out, nil
}
