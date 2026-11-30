package service

// 用量表的保留期清理与分级压缩。定时任务仍是 node 的 retention:node 与 node:compact（任务名不变），由 node 按表委托到这里。

import (
	"context"
	"fmt"
	"time"
)

const (
	// RawRetentionDays 是流量上报留档与在线来源的保留期。
	RawRetentionDays = 31
	// RollupRetentionDays 是两张流量小时汇总的保留期。
	RollupRetentionDays = 400

	// 压缩各层的年龄下限（用户 2026-11-10 定：保留期不变，越旧压得越狠）。留档的下限在库函数里另有一道
	// （迁移 00142 的 trim_node_traffic_reports），这里传得更早也只会被收回去；改这里的数要同时改库函数。

	// ReportDetailDays 天以后，没有问题的流量上报清空条目原文。
	ReportDetailDays = 3
	// UserHourlyDetailDays 天以后，节点 × 订阅的小时汇总按北京时间并成每天一行。
	// 按小时读它的最远是流量排行（30 天区间 + 快照最早 31 天前 = 61 天），再往前只有按北京时间分天的读取，合并后结果不变。
	UserHourlyDetailDays = 63

	compactTrimBatch = 5000
)

// PurgeRetention 按表的保留期删一批过期行（最多 batch 行），返回删除行数。table 只认本模块的五张表。
func (s *Service) PurgeRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error) {
	switch table {
	case "node_traffic_reports":
		return s.repo.PurgeTrafficReports(ctx, now.AddDate(0, 0, -RawRetentionDays), batch)
	case "node_alive_ips":
		return s.repo.PurgeAliveIPs(ctx, now.AddDate(0, 0, -RawRetentionDays), batch)
	case "node_traffic_hourly":
		return s.repo.PurgeTrafficHourly(ctx, now.AddDate(0, 0, -RollupRetentionDays), batch)
	case "node_user_traffic_hourly":
		return s.repo.PurgeUserTrafficHourly(ctx, now.AddDate(0, 0, -RollupRetentionDays), batch)
	case "node_usage_daily":
		return s.repo.PurgeUsageDaily(ctx, now.AddDate(0, 0, -UsageRetentionDays), batch)
	default:
		return 0, fmt.Errorf("未知的保留期清理表: %s", table)
	}
}

// CompactTraffic 压缩保留期内的流量历史（now 是 UTC 时刻），返回清空了条目原文的上报数与并进日行的小时行数：
//   - 上报留档：超过 ReportDetailDays 天、没有问题的上报清空条目原文（按天分段、每段分批）；
//   - 节点 × 订阅小时汇总：超过 UserHourlyDetailDays 天的按北京时间一天并成零点那一行。
//
// 每一步都可以重跑：已经压过的什么都不做。出错时返回已完成的计数。
func (s *Service) CompactTraffic(ctx context.Context, now time.Time) (trimmed, merged int64, err error) {
	// 流量留档：按天给时间段，每段分批清到清不出为止。
	trimTo := now.AddDate(0, 0, -ReportDetailDays)
	for from := now.AddDate(0, 0, -RawRetentionDays); from.Before(trimTo); from = from.Add(24 * time.Hour) {
		to := from.Add(24 * time.Hour)
		if to.After(trimTo) {
			to = trimTo
		}
		for {
			n, err := s.repo.TrimTrafficReports(ctx, from, to, compactTrimBatch)
			trimmed += n
			if err != nil {
				return trimmed, merged, err
			}
			if n < compactTrimBatch {
				break
			}
		}
	}

	// 节点 × 订阅小时汇总：整天都够年龄的北京日才合并（零点行落在 UTC 16:00）。
	lastDay := usageDay(now.AddDate(0, 0, -UserHourlyDetailDays-1))
	firstDay := usageDay(now.AddDate(0, 0, -RollupRetentionDays))
	for day := firstDay; !day.After(lastDay); day = day.AddDate(0, 0, 1) {
		start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, usageLoc)
		n, err := s.repo.RollupUserTrafficDay(ctx, start.UTC())
		merged += n
		if err != nil {
			return trimmed, merged, err
		}
	}
	return trimmed, merged, nil
}
