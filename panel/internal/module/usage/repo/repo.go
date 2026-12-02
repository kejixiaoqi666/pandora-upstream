// Package repo 是 usage 模块唯一使用 GORM 的数据访问层：节点上报的流量留档、两张流量小时汇总、在线来源与在线设备每日历史。
//
// 表名沿用 node_ 前缀（2026-11-12 从 node 模块拆出，表不改名）：node_traffic_reports、node_traffic_hourly、
// node_user_traffic_hourly、node_alive_ips、node_usage_daily。
package repo

import (
	"encoding/json"

	"github.com/aegispanel/aegis/internal/pkg/db"
)

// Repo 是 usage 相关表的访问入口。
type Repo struct{ d *db.DB }

// New 构造 Repo。
func New(d *db.DB) *Repo { return &Repo{d: d} }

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
