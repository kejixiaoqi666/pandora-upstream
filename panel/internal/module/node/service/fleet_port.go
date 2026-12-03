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
	// RecordUpgradeReport 按节点回报对账升级任务（原因码与详情已由 node 规整）
	RecordUpgradeReport(ctx context.Context, serverID uuid.UUID, r fleetsvc.UpgradeReport, at time.Time) error
	// SucceedUpgradeBySHA 按 Hello 自报的摘要把对应任务判成功
	SucceedUpgradeBySHA(ctx context.Context, serverID uuid.UUID, sha string, at time.Time) error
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
	return s.fleet.RecordUpgradeReport(ctx, serverID, r, at)
}

// succeedUpgradeBySHA：新 Hello 自报的摘要等于未结束任务（或这台最近一次已超时的任务）的目标 = 升级成功。
func (s *Service) succeedUpgradeBySHA(ctx context.Context, serverID uuid.UUID, h Hello, at time.Time) error {
	sha := agentInfo(h).BinarySHA256
	if sha == nil {
		return nil
	}
	return s.fleet.SucceedUpgradeBySHA(ctx, serverID, *sha, at)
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
	return fleetsvc.UpgradeServer{ID: m.ID, Ready: m.Status == ServerReady, AgentVersion: m.AgentVersion, BinarySHA256: m.BinarySHA256}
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

// UpgradeSession 是这台服务器在途会话的升级事实（fleetsvc.Servers）；节点通道没装配（worker）时没有。
func (s *Service) UpgradeSession(serverID uuid.UUID) (fleetsvc.SessionUpgradeInfo, bool) {
	if s.sessions == nil {
		return fleetsvc.SessionUpgradeInfo{}, false
	}
	return s.sessions.UpgradeInfo(serverID)
}

// SendUpgrade 经会话下发 Command.upgrade（fleetsvc.Servers）；节点通道没装配时排不上。
func (s *Service) SendUpgrade(serverID uuid.UUID, cmd fleetsvc.UpgradeCommand) bool {
	return s.sessions != nil && s.sessions.SendUpgrade(serverID, cmd)
}

// ServerChanged 推一条服务器行变更（fleetsvc.Servers）。
func (s *Service) ServerChanged(ctx context.Context, serverID uuid.UUID) {
	s.serverChanged(ctx, realtime.OpUpdate, serverID)
}

// InstallBaseURL 是安装与在线升级的下载地址（fleetsvc.Servers）：与安装命令同口径，设了通信域名就用它。
func (s *Service) InstallBaseURL(ctx context.Context) string {
	return s.installTarget(ctx).BaseURL
}
