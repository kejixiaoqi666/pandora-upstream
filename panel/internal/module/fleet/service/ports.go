package service

import (
	"context"

	"github.com/google/uuid"
)

// UpgradeServer 是判断一台服务器能不能在线升级要的服务器事实（node 的 servers 行）。
type UpgradeServer struct {
	ID uuid.UUID
	// Ready：服务器处于就绪状态（node 的 ServerReady）
	Ready        bool
	AgentVersion *string
	BinarySHA256 *string
}

// Servers 是 fleet 要 node 提供的东西；*nodesvc.Service 实现它（app 里 UseServers 装配）。
type Servers interface {
	// UpgradeServers 按 id 批量读未删除的服务器（一条 SQL；在调用方事务里时加入它）；不存在的不在结果里
	UpgradeServers(ctx context.Context, ids []uuid.UUID) ([]UpgradeServer, error)
	// UpgradeSession 是这台服务器在途会话的升级事实；没有在途会话（或节点通道没装配）时 ok 为 false
	UpgradeSession(serverID uuid.UUID) (info SessionUpgradeInfo, ok bool)
	// SendUpgrade 给这台服务器的在途会话排一条 Command.upgrade；排不上返回 false
	SendUpgrade(serverID uuid.UUID, cmd UpgradeCommand) bool
	// ServerChanged 推一条服务器行变更（后台服务器列表跟着刷新）
	ServerChanged(ctx context.Context, serverID uuid.UUID)
	// InstallBaseURL 是安装与在线升级的下载地址：设了通信域名就是它，否则是装配节点通道时的安装目标；都没有为空
	InstallBaseURL(ctx context.Context) string
}

// UseServers 只在启动装配时调用。
func (s *Service) UseServers(p Servers) { s.servers = p }
