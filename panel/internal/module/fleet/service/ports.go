package service

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// UpgradeServer 是判断一台服务器能不能在线升级要的服务器事实（node 的 servers 行）；各台机器的事实在会话里（UpgradeSessions）。
type UpgradeServer struct {
	ID uuid.UUID
	// Ready：服务器处于就绪状态（node 的 ServerReady）
	Ready bool
}

// RolloutInstance 是节点端收敛要的一台在役机器的事实（node 的 servers、server_instances、nodes）；会话里的事实另经 UpgradeSessions 给。
type RolloutInstance struct {
	ServerID, InstanceID uuid.UUID
	ServerName           string
	// Ready：服务器处于就绪状态
	Ready bool
	// LastSeen 是这台机器最近一次心跳；还没有过为 nil
	LastSeen *time.Time
	// FailedNodes 是服务器名下启用的节点里因程序原因没起来的个数（runtime_reason 以 not_started / config_apply_failed 开头）
	FailedNodes int
}

// Servers 是 fleet 要 node 提供的东西；*nodesvc.Service 实现它（app 里 UseServers 装配）。
type Servers interface {
	// RolloutInstances 是每台未删除服务器下每台在役机器的事实（一条 SQL；已下线的口径同 RetiredInstances），按服务器 id、机器 id
	RolloutInstances(ctx context.Context) ([]RolloutInstance, error)
	// UpgradeServers 按 id 批量读未删除的服务器（一条 SQL；在调用方事务里时加入它）；不存在的不在结果里
	UpgradeServers(ctx context.Context, ids []uuid.UUID) ([]UpgradeServer, error)
	// RetiredInstances 是这些机器里已下线的（吊销、换机：有被吊销的身份、没有有效或待生效的）；没有身份记录的不算下线。
	// 一条 SQL，在调用方事务里时加入它
	RetiredInstances(ctx context.Context, instanceIDs []uuid.UUID) (map[uuid.UUID]bool, error)
	// UpgradeSessions 是这台服务器每台连着的机器的升级事实（主实例在前，其余按实例 id）；没有在途会话（或节点通道没装配）时为空
	UpgradeSessions(serverID uuid.UUID) []SessionUpgradeInfo
	// SendUpgrade 给这台服务器的这台机器的在途会话排一条 Command.upgrade；排不上返回 false
	SendUpgrade(serverID, instanceID uuid.UUID, cmd UpgradeCommand) bool
	// ServerChanged 推一条服务器行变更（后台服务器列表跟着刷新）
	ServerChanged(ctx context.Context, serverID uuid.UUID)
	// InstallBaseURL 是安装与在线升级的下载地址：设了通信域名就是它，否则是装配节点通道时的安装目标；都没有为空
	InstallBaseURL(ctx context.Context) string
}

// UseServers 只在启动装配时调用。
func (s *Service) UseServers(p Servers) { s.servers = p }
