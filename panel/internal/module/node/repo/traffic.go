package repo

// 流量上报入账里属于节点的部分：节点倍率；留档与小时汇总在 usage 模块。只给 service 的 IngestTraffic 用，都在它的事务里执行。

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/pkg/db"
)

// NodeRateRule 是一个节点的计费倍率规则：基础倍率与时段倍率（traffic_rate_schedule 的 JSON 文本）。
type NodeRateRule struct {
	Rate     decimal.Decimal
	Schedule string
}

// ServerNodeRateRules 取这台服务器上给定节点的倍率规则；不属于这台服务器的节点不在结果里（不看删除与在役状态，名单另判）。
// 同时按 id 升序给这些节点行加 FOR NO KEY UPDATE 并持到提交（流量入账用，锁序的第一步）：之后扣量要锁独立节点授权行（00183），
// 删节点是「节点行 → 授权」，入账要是到最后 AddNodeUsage 才锁节点行就与它反序（40P01）；这些行本来就会被 AddNodeUsage 改，
// 只是把锁提前。不挡授权、商品插入要的 KEY SHARE。
func (r *Repo) ServerNodeRateRules(ctx context.Context, serverID uuid.UUID, nodeIDs []uuid.UUID) (map[uuid.UUID]NodeRateRule, error) {
	out := make(map[uuid.UUID]NodeRateRule, len(nodeIDs))
	if len(nodeIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		ID                  uuid.UUID       `gorm:"column:id"`
		TrafficRate         decimal.Decimal `gorm:"column:traffic_rate"`
		TrafficRateSchedule string          `gorm:"column:traffic_rate_schedule"`
	}
	err := r.d.Conn(ctx).Raw(`SELECT id, traffic_rate, traffic_rate_schedule::text AS traffic_rate_schedule FROM nodes WHERE server_id = ? AND id IN ? ORDER BY id FOR NO KEY UPDATE`, serverID, nodeIDs).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = NodeRateRule{
			Rate:     row.TrafficRate,
			Schedule: row.TrafficRateSchedule,
		}
	}
	return out, nil
}

// satSumSQL 生成 bigint 的饱和加法表达式（超过上限封顶，不报溢出让整份上报回滚）。
func satSumSQL(cur, add string) string {
	return "CASE WHEN " + cur + " > 9223372036854775807 - " + add +
		" THEN 9223372036854775807 ELSE " + cur + " + " + add + " END"
}

// jsonArray 编成 JSON 数组字符串（nil 切片编成 "[]"），给 jsonb_to_recordset 当一个参数用。
func jsonArray[T any](rows []T) (string, error) {
	if len(rows) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(rows)
	return string(b), err
}

// IsRetryable 判断是不是死锁（40P01）或序列化失败（40001）：整个事务已回滚，整笔重来是安全的。
func IsRetryable(err error) bool { return db.IsRetryable(err) }
