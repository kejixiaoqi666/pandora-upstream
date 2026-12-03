package service

// 用量表的保留期清理与分级压缩。定时任务仍是 node 的 retention:node 与 node:compact（任务名不变），由 node 按表委托到这里。
// 保留天数取后台「数据保留」设置（settings 的 retention 组），每次现读。

import (
	"context"
	"fmt"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

const (
	// ProblemReportDays 是有问题的上报（有不合规或名单外条目）至少留的天数，库函数 purge_node_traffic_reports 守着同一个数。
	ProblemReportDays = 31

	// 压缩各层的年龄下限（用户 2026-11-10 定：越旧压得越狠）。留档的下限在库函数里另有一道
	// （迁移 00142 的 trim_node_traffic_reports），这里传得更早也只会被收回去；改这里的数要同时改库函数。

	// ReportDetailDays 天以后，没有问题的流量上报清空条目原文。
	ReportDetailDays = 3

	// ReportKeyDays 是流量上报去重键（node_traffic_report_keys）留的天数，库函数 purge_node_traffic_report_keys 守着同一个数。
	// 要长于节点端重发的时限（pdnd maxInflightAge，48 小时）；不跟后台设置走，去重键进核心备份，留得越短备份越小。
	ReportKeyDays = 3

	compactTrimBatch = 5000
)

// PurgeRetention 按表的保留期删一批过期行（最多 batch 行），返回删除行数。table 只认本模块的六张表。
func (s *Service) PurgeRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error) {
	r, err := settingssvc.ReadRetention(ctx, s.retention)
	if err != nil {
		return 0, err
	}
	days := func(field string) time.Time { return now.AddDate(0, 0, -r.Get(field)) }
	switch table {
	case "node_traffic_reports":
		// 没问题的上报按设置删；有问题的由库函数留满 ProblemReportDays
		return s.repo.PurgeTrafficReports(ctx, days(settingssvc.RetentionTrafficReports), batch)
	case "node_traffic_report_keys":
		return s.repo.PurgeTrafficReportKeys(ctx, now.AddDate(0, 0, -ReportKeyDays), batch)
	case "node_alive_ips":
		return s.repo.PurgeAliveIPs(ctx, days(settingssvc.RetentionProfile), batch)
	case "node_traffic_hourly":
		return s.repo.PurgeTrafficHourly(ctx, days(settingssvc.RetentionTrafficRollup), batch)
	case "node_user_traffic_hourly":
		return s.repo.PurgeUserTrafficHourly(ctx, days(settingssvc.RetentionUserTrafficDaily), batch)
	case "node_usage_daily":
		return s.repo.PurgeUsageDaily(ctx, days(settingssvc.RetentionProfile), batch)
	default:
		return 0, fmt.Errorf("未知的保留期清理表: %s", table)
	}
}

// CompactTraffic 压缩保留期内的流量历史（now 是 UTC 时刻），返回清空了条目原文的上报数与并进日行的小时行数：
//   - 上报留档：超过 ReportDetailDays 天、没有问题的上报清空条目原文（按天分段、每段分批）；
//   - 节点 × 订阅小时汇总：超过设置里「按小时」天数的，按北京时间一天并成零点那一行。
//
// 每一步都可以重跑：已经压过的什么都不做。出错时返回已完成的计数。
func (s *Service) CompactTraffic(ctx context.Context, now time.Time) (trimmed, merged int64, err error) {
	r, err := settingssvc.ReadRetention(ctx, s.retention)
	if err != nil {
		return 0, 0, err
	}
	// 流量留档：按天给时间段，每段分批清到清不出为止。从留得最久的一类（有问题的上报）往近处走。
	trimTo := now.AddDate(0, 0, -ReportDetailDays)
	for from := now.AddDate(0, 0, -max(ProblemReportDays, r.Get(settingssvc.RetentionTrafficReports))); from.Before(trimTo); from = from.Add(24 * time.Hour) {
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
	// 按小时读它的最远是流量排行；排行在设置的「按小时」天数以前只精确到天（待拍板第 2 项）。
	lastDay := usageDay(now.AddDate(0, 0, -r.Get(settingssvc.RetentionUserTrafficHourly)-1))
	firstDay := usageDay(now.AddDate(0, 0, -r.Get(settingssvc.RetentionUserTrafficDaily)))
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
