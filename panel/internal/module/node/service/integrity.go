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
