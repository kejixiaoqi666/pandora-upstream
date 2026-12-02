package repo

// 历史数据的分级压缩：保留期内越旧留得越稀。规则与层级下限在库函数里（迁移 00142），这里只是调用。

import (
	"context"
	"time"
)

// ThinMetrics 调库函数 thin_node_metrics(from, to, tier) 降采样一段指标点，返回删除行数。from 必须是整点，一次最多 1 天。
func (r *Repo) ThinMetrics(ctx context.Context, from, to time.Time, tier int) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw("SELECT thin_node_metrics(?, ?, ?)", from, to, tier).Scan(&n).Error
	return n, err
}
