package service

// 历史数据的分级压缩（用户 2026-11-10 定：保留期不变，越旧压得越狠，不漏关键信息）。保留期清理在 retention.go。

import (
	"context"
	"time"

	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
)

// 指标各层的年龄下限（流量留档与小时汇总的在 usage 模块）。指标的下限在库函数里另有一道（迁移 00142 的 thin_node_metrics），
// 这里传得更早也只会被收回去；改这里的数要同时改库函数。
const (
	// MetricsRawDays 天以内的指标点原样留着（产品读最近 24 小时，待拍板第 6 项），之后按 5 分钟一桶降采样。
	MetricsRawDays = 1
	// MetricsFineDays 天以后按 1 小时一桶。
	MetricsFineDays = 7
	// metricsThinStep 是一次降采样的时间段（库函数一次最多 1 天；取 6 小时让单条语句远低于 15 秒的语句超时）。
	metricsThinStep = 6 * time.Hour
)

// CompactResult 是一轮压缩各自处理的行数。
type CompactResult struct {
	MetricsThinned  int64 // 删掉的指标点
	ReportsTrimmed  int64 // 清空了条目原文的上报
	HourlyMerged    int64 // 并进日行的小时行
	PeerLossTrimmed int64 // 过期的对端网段重传小时汇总
}

// CompactHistory 跑一轮分级压缩：指标降采样，再交给 usage 清流量留档原文、按日合并节点 × 订阅小时汇总。
// 每一步都可以重复执行（处理过的时间段再跑一遍什么都不变），所以每天把保留期内够年龄的时间段全走一遍，漏跑的天自动补上。
// ctx 到期或出错就停在当前位置返回，已做的不回退，下一轮接着做。
func (s *Service) CompactHistory(ctx context.Context) (CompactResult, error) {
	var res CompactResult
	r, err := settingssvc.ReadRetention(ctx, s.retention)
	if err != nil {
		return res, err
	}
	now := s.now().UTC()
	hour := now.Truncate(time.Hour)

	// 指标：从保留期最早的一端往近处走，7 天以前用 1 小时桶，2～7 天用 5 分钟桶。
	fineFrom := hour.AddDate(0, 0, -MetricsFineDays)
	rawFrom := hour.AddDate(0, 0, -MetricsRawDays)
	for from := hour.AddDate(0, 0, -r.Get(settingssvc.RetentionMetrics)); from.Before(rawFrom); from = from.Add(metricsThinStep) {
		tier, limit := 2, fineFrom
		if !from.Before(fineFrom) {
			tier, limit = 1, rawFrom
		}
		to := from.Add(metricsThinStep)
		if to.After(limit) {
			to = limit
		}
		n, err := s.repo.ThinMetrics(ctx, from, to, tier)
		res.MetricsThinned += n
		if err != nil {
			return res, err
		}
	}

	n, err := s.repo.TrimPeerLoss(ctx, now.Add(-PeerLossRetention))
	res.PeerLossTrimmed = n
	if err != nil {
		return res, err
	}

	res.ReportsTrimmed, res.HourlyMerged, err = s.usage.CompactTraffic(ctx, now)
	return res, err
}
