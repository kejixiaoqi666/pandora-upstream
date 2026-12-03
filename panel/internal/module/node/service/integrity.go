package service

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/integrity"
)

// ServerOfflineAlertAfter 是巡检「服务器长时间离线」的门槛：在用的服务器超过这么久没心跳才算。
// 远长于后台「失联」的 NodeStaleAfter（90 秒），面板重启、节点升级、短时断网都不会报。
const ServerOfflineAlertAfter = 30 * time.Minute

// CheckLongOfflineServers 检查在用却长时间没心跳的服务器（状态 ready、名下有在役节点），只报警不改状态。
// 有新鲜节点时下发会先摘掉它们（preferFresh），用户多半拿不到这些线路，而后台不提醒就没人知道。
func (s *Service) CheckLongOfflineServers(ctx context.Context, now time.Time) (integrity.Result, error) {
	rows, err := s.repo.LongOfflineServerRows(ctx, now.Add(-ServerOfflineAlertAfter))
	if err != nil {
		return integrity.Result{}, err
	}
	return integrity.FromRows(rows), nil
}

// CheckRetiredRuntime 检查退役后的运行状态残留，只报警不修数据。
// 00144 CHECK 保护 runtime_status；这里同时检查原因与时间，覆盖历史残留和不完整的清理。
func (s *Service) CheckRetiredRuntime(ctx context.Context) (integrity.Result, error) {
	rows, err := s.repo.RetiredRuntimeRows(ctx)
	if err != nil {
		return integrity.Result{}, err
	}
	return integrity.FromRows(rows), nil
}

// ZeroTrafficAlertAfter 是巡检「在役节点长时间零流量」的门槛：节点建满这么久、这么久里一个字节都没有才算。
// 冷门线路一天没人用很常见，两天全无多半是入站不通（曾有节点心跳正常、入站全断，后台一直显示运行中）。
const ZeroTrafficAlertAfter = 48 * time.Hour

// CheckZeroTrafficNodes 检查能下发、在启用的权限组里、服务器 ServerOfflineAlertAfter 内有心跳、建满 ZeroTrafficAlertAfter，
// 但最近 ZeroTrafficAlertAfter 上下行合计为 0 的节点，只报警不改状态。心跳只说明机器连得出来，不说明用户连得进去，流量是唯一的旁证。
// 候选由本模块给，流量经 usage 的 NodeTrafficSince 只按候选节点读小时汇总（一条 SQL，不碰在线来源表）。样例是节点 id（新的在前）。
func (s *Service) CheckZeroTrafficNodes(ctx context.Context, now time.Time) (integrity.Result, error) {
	if s.usage == nil {
		return integrity.Result{}, errUsageMissing
	}
	since := now.Add(-ZeroTrafficAlertAfter)
	ids, err := s.repo.ZeroTrafficCandidates(ctx, since, now.Add(-ServerOfflineAlertAfter))
	if err != nil {
		return integrity.Result{}, err
	}
	out := integrity.Result{Sample: []string{}}
	if len(ids) == 0 {
		return out, nil
	}
	// 小时桶按起点算：窗口起点往前取整到整点，含 since 的那个桶也算，宁可少报
	traffic, err := s.usage.NodeTrafficSince(ctx, ids, since.Truncate(time.Hour))
	if err != nil {
		return integrity.Result{}, err
	}
	for _, id := range ids {
		if traffic[id] > 0 {
			continue
		}
		out.Count++
		if len(out.Sample) < integrity.SampleLimit {
			out.Sample = append(out.Sample, id.String())
		}
	}
	return out, nil
}
