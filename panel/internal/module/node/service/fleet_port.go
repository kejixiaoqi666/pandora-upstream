package service

// node 与 fleet 之间的两向端口：node 经 Fleet 调 fleet 的在线升级（会话收到的回报、Hello 对账、后台服务器列表、超时巡检）；
// fleet 要的服务器事实、会话收发、实时推送与下载地址由 *Service 实现 fleetsvc.Servers（app 里 UseServers 装配）。
// fleet 不 import node，所以升级与 CA 的类型都定义在 fleet。

import (
	"context"
	"time"

	"github.com/google/uuid"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// upgradeDetailMaxBytes 是节点回报的升级详情落库前截到的字节数。
const upgradeDetailMaxBytes = 1024

// Fleet 是 node 用到的 fleet service 方法。
type Fleet interface {
	// ServerUpgradeViews 是后台列表与详情的「能不能升级」与「最近一次任务」
	ServerUpgradeViews(ctx context.Context, servers []fleetsvc.UpgradeServer) (map[uuid.UUID]fleetsvc.ServerUpgradeOption, map[uuid.UUID]fleetsvc.ServerUpgradeJob, error)
	// InstanceUpgradeViews 是这台服务器下每台机器「能不能升级」与最近一次升级任务（后台机器列表）
	InstanceUpgradeViews(ctx context.Context, m fleetsvc.UpgradeServer, instanceIDs []uuid.UUID) (map[uuid.UUID]fleetsvc.ServerUpgradeOption, map[uuid.UUID]fleetsvc.ServerUpgradeJob, error)
	// RecordUpgradeReport 按一台机器的回报对账它的升级任务（原因码与详情已由 node 规整）
	RecordUpgradeReport(ctx context.Context, serverID, instanceID uuid.UUID, r fleetsvc.UpgradeReport, at time.Time) error
	// SucceedUpgradeBySHA 按一台机器 Hello 自报的摘要把它对应的任务判成功
	SucceedUpgradeBySHA(ctx context.Context, serverID, instanceID uuid.UUID, sha string, at time.Time) error
	// WatchUpgrades 是超时巡检（任务 node:upgrade_watch）
	WatchUpgrades(ctx context.Context) (int, error)
}

var (
	_ Fleet            = (*fleetsvc.Service)(nil)
	_ fleetsvc.Servers = (*Service)(nil)
)

// UseFleet 只在启动装配时调用（不并发安全）。
func (s *Service) UseFleet(f Fleet) { s.fleet = f }

// RecordUpgradeReport 按节点回报对账升级任务（SessionBackend）：先按节点自报文本的口径规整原因码与详情，再交 fleet。
// 回报来自哪台机器取 ctx 里的实例（会话层带上）；没有时按主实例（实例 id = 服务器 id）。
func (s *Service) RecordUpgradeReport(ctx context.Context, serverID uuid.UUID, r fleetsvc.UpgradeReport, at time.Time) error {
	if c := cleanText(r.ReasonCode, maxFailReasonChars); c != nil {
		r.ReasonCode = *c
	} else {
		r.ReasonCode = ""
	}
	if d := truncateBytes(r.Detail, upgradeDetailMaxBytes); d != nil {
		r.Detail = *d
	} else {
		r.Detail = ""
	}
	return s.fleet.RecordUpgradeReport(ctx, serverID, instanceOrMain(ctx, serverID), r, at)
}

// instanceOrMain 是 ctx 里这条流所属的机器；没有（老路径、测试）时是主实例。
func instanceOrMain(ctx context.Context, serverID uuid.UUID) uuid.UUID {
	if inst, ok := instanceFrom(ctx); ok {
		return inst
	}
	return serverID
}

// succeedUpgradeBySHA：这台机器新 Hello 自报的摘要等于它未结束任务（或它最近一次已超时的任务）的目标 = 升级成功。
func (s *Service) succeedUpgradeBySHA(ctx context.Context, serverID uuid.UUID, h Hello, at time.Time) error {
	sha := agentInfo(h).BinarySHA256
	if sha == nil {
		return nil
	}
	return s.fleet.SucceedUpgradeBySHA(ctx, serverID, instanceOrMain(ctx, serverID), *sha, at)
}

// WatchUpgrades 超时巡检（worker 任务 node:upgrade_watch 每分钟调，任务名不变），交 fleet。
func (s *Service) WatchUpgrades(ctx context.Context) (int, error) {
	return s.fleet.WatchUpgrades(ctx)
}

// ServerUpgradeViews 把服务器行转成 fleet 要的事实，再取「能不能升级」与「最近一次任务」。
func (s *Service) ServerUpgradeViews(ctx context.Context, rows []model.Server) (map[uuid.UUID]fleetsvc.ServerUpgradeOption, map[uuid.UUID]fleetsvc.ServerUpgradeJob, error) {
	facts := make([]fleetsvc.UpgradeServer, len(rows))
	for i, m := range rows {
		facts[i] = upgradeServerOf(m)
	}
	return s.fleet.ServerUpgradeViews(ctx, facts)
}

func upgradeServerOf(m model.Server) fleetsvc.UpgradeServer {
	return fleetsvc.UpgradeServer{ID: m.ID, Ready: m.Status == ServerReady}
}

// UpgradeServers 按 id 批量读未删除的服务器（fleetsvc.Servers；一条 SQL，加入调用方事务）。
func (s *Service) UpgradeServers(ctx context.Context, ids []uuid.UUID) ([]fleetsvc.UpgradeServer, error) {
	rows, err := s.repo.ServersByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]fleetsvc.UpgradeServer, len(rows))
	for i, m := range rows {
		out[i] = upgradeServerOf(m)
	}
	return out, nil
}

// RetiredInstances 是这些机器里已下线的（fleetsvc.Servers；一条 SQL，加入调用方事务）。
func (s *Service) RetiredInstances(ctx context.Context, instanceIDs []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := make(map[uuid.UUID]bool)
	if len(instanceIDs) == 0 {
		return out, nil
	}
	ids, err := s.repo.RetiredInstances(ctx, instanceIDs)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// RolloutInstances 是每台未删除服务器下每台在役机器的事实（fleetsvc.Servers；一条 SQL），给节点端收敛。
func (s *Service) RolloutInstances(ctx context.Context) ([]fleetsvc.RolloutInstance, error) {
	rows, err := s.repo.RolloutInstances(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]fleetsvc.RolloutInstance, len(rows))
	for i, m := range rows {
		out[i] = fleetsvc.RolloutInstance{
			ServerID: m.ServerID, InstanceID: m.InstanceID, ServerName: m.ServerName,
			Ready: m.ServerStatus == ServerReady, LastSeen: m.LastHeartbeatAt, FailedNodes: m.FailedNodes,
		}
	}
	return out, nil
}

// UpgradeSessions 是这台服务器每台连着的机器的升级事实（fleetsvc.Servers）；节点通道没装配（worker）时为空。
func (s *Service) UpgradeSessions(serverID uuid.UUID) []fleetsvc.SessionUpgradeInfo {
	if s.sessions == nil {
		return nil
	}
	return s.sessions.UpgradeSessions(serverID)
}

// SendUpgrade 经这台机器的会话下发 Command.upgrade（fleetsvc.Servers）；节点通道没装配时排不上。
func (s *Service) SendUpgrade(serverID, instanceID uuid.UUID, cmd fleetsvc.UpgradeCommand) bool {
	return s.sessions != nil && s.sessions.SendUpgrade(serverID, instanceID, cmd)
}

// ServerChanged 推一条服务器行变更（fleetsvc.Servers）。
func (s *Service) ServerChanged(ctx context.Context, serverID uuid.UUID) {
	s.serverChanged(ctx, realtime.OpUpdate, serverID)
}

// InstallBaseURL 是安装与在线升级的下载地址（fleetsvc.Servers）：与安装命令同口径，设了通信域名就用它。
func (s *Service) InstallBaseURL(ctx context.Context) string {
	return s.installTarget(ctx).BaseURL
}
