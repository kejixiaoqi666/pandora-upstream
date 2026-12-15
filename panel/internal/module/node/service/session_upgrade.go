package service

// 在线升级在会话层的部分：升级事实只取自本条流的 Hello 和心跳；Command.upgrade 作为普通消息排队（计入队列上限）；
// UpgradeReport 交数据面对账（upgrades.go）。

import (
	"context"

	"github.com/google/uuid"
	"go.uber.org/zap"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
)

// UpgradeSessions 返回这台服务器每台连着的机器的升级事实（主实例在前，其余按实例 id 升序）；会话在结束中的不算。
// 一台服务器有几台机器时在线升级逐台各发一条任务（fleet 的 RequestUpgrades）。
func (m *Sessions) UpgradeSessions(serverID uuid.UUID) []fleetsvc.SessionUpgradeInfo {
	var out []fleetsvc.SessionUpgradeInfo
	for _, s := range m.sessionsOf(serverID) {
		if s.Ending() {
			continue
		}
		info := s.upgrade
		info.SessionID = s.id
		s.mu.Lock()
		info.Report = s.preflight
		s.mu.Unlock()
		info.InstanceID = s.instanceID
		if s.instanceID == serverID {
			out = append([]fleetsvc.SessionUpgradeInfo{info}, out...)
			continue
		}
		out = append(out, info)
	}
	return out
}

// SendUpgrade 给这台服务器这台机器的在途会话排一条 Command.upgrade：没有在途会话、没协商 upgrade_v1（退回另要 revert_v1）、
// 会话在结束中或队列满时返回 false。
func (m *Sessions) SendUpgrade(serverID, instanceID uuid.UUID, cmd fleetsvc.UpgradeCommand) bool {
	m.mu.Lock()
	s := m.byServer[serverID][instanceID]
	m.mu.Unlock()
	if s == nil || !s.upgrade.UpgradeV1 || (cmd.Revert && !s.upgrade.RevertV1) {
		return false
	}
	if cmd.SessionID != "" && cmd.SessionID != s.id {
		return false
	}
	return s.enqueue(Outbound{Kind: OutUpgrade, Upgrade: cmd})
}

// HandleUpgradeReport 把节点的升级回报交数据面对账；失败只记日志，不断流（节点下次 Hello 还会带上结局）。
// 回报只对账这台机器自己的任务（实例 id 经 ctx 带给数据面）。
func (s *Session) HandleUpgradeReport(ctx context.Context, r fleetsvc.UpgradeReport) {
	ctx = withInstance(ctx, s.instanceID)
	if err := s.m.b.RecordUpgradeReport(ctx, s.serverID, r, s.m.now()); err != nil {
		s.log(ctx).Error("记录升级回报失败", zap.String("job_id", r.JobID.String()), zap.Int("phase", int(r.Phase)), zap.Error(err))
	}
}
