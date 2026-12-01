package service

import (
	"context"
	"fmt"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// 保留期取后台「数据保留」设置（settings 的 retention 组）：指标（metrics_days）、链式成员用量（traffic_rollup_days）；
// 流量留档、在线来源、流量小时汇总、在线设备每日历史的清理在 usage 模块，防御上报三张表的在 security 模块，也都读同一组设置。
// 安装令牌：没用过的过期或作废满 30 天就删（10-14 定）；用过的跟身份走，不删。
// 库里的 bootstrap_tokens_guard（迁移 00037）写死了同一个 30 天，改这里要另写迁移改它。
const BootstrapTokenRetentionDays = 30

// UseRetention 接上数据保留设置（启动装配时调用，不并发安全）。
func (s *Service) UseRetention(src settingssvc.RetentionSource) { s.retention = src }

// RetentionTables 是保留期清理的表名，定时任务按这个顺序逐表清（含 usage 的六张、security 的四张，任务名 retention:node 不变）。
var RetentionTables = []string{"node_traffic_reports", "node_traffic_report_keys", "node_metrics", "node_alive_ips", "node_traffic_hourly", "node_user_traffic_hourly", "bootstrap_tokens",
	"node_defense_watermarks", "node_defense_hourly", "node_defense_auth_sources", "node_usage_daily", "chain_member_usage_hourly", "node_defense_daily"}

// PurgeRetention 删 table 里过了保留期的一批（最多 batch 行），返回删除行数；table 不在 RetentionTables 里返回错误。
// usage 的表（流量留档、在线来源、流量小时汇总、在线设备每日历史）交给 usage、防御上报的表交给 security，按它们的保留期删。
func (s *Service) PurgeRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error) {
	switch table {
	case "node_traffic_reports", "node_traffic_report_keys", "node_alive_ips", "node_traffic_hourly", "node_user_traffic_hourly", "node_usage_daily":
		return s.usage.PurgeRetention(ctx, table, now, batch)
	case "node_defense_watermarks", "node_defense_hourly", "node_defense_auth_sources", "node_defense_daily":
		return s.defense.PurgeDefenseRetention(ctx, table, now, batch)
	case "node_metrics", "chain_member_usage_hourly":
		r, err := settingssvc.ReadRetention(ctx, s.retention)
		if err != nil {
			return 0, err
		}
		if table == "node_metrics" {
			return s.repo.PurgeMetrics(ctx, now.AddDate(0, 0, -r.Get(settingssvc.RetentionMetrics)), batch)
		}
		return s.repo.PurgeChainMemberUsage(ctx, now.AddDate(0, 0, -r.Get(settingssvc.RetentionTrafficRollup)), batch)
	case "bootstrap_tokens":
		// 截止时刻在库里按 now() 算（与触发器同一个时钟），见 repo.PurgeBootstrapTokens
		return s.repo.PurgeBootstrapTokens(ctx, BootstrapTokenRetentionDays, batch)
	default:
		return 0, fmt.Errorf("未知的保留期清理表: %s", table)
	}
}
