package service

// 节点通道各部分之间的类型与调用口：CA、身份与接入令牌（identity*.go、enroll.go）、会话管理（session*.go：对齐、下发、回执、
// 心跳、续期）、名单与订阅线路（delivery.go、roster.go、node_source.go）、出站分流与节点配置文档（routing*.go、config_docs.go）、
// 流量入账与在线、指标（traffic_ingest.go、online.go、metrics.go）。
// 会话层只经下面这些方法拿名单与配置、交上报；各方法在各自主题的文件里实现。

import (
	"net/netip"

	"github.com/google/uuid"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
)

// ServedOnServerCond 在 repo 包（repo.ServedOnServerCond）：一台服务器「该跑哪些节点」的唯一口径，
// 名单（Rosters）与配置（ServerConfigs）按同一个节点集合给。

// RosterUser 是名单里的一个用户。
type RosterUser struct {
	// UID 是 subscriptions.node_uid
	UID int64
	// UUID 是 subscriptions.proxy_uuid
	UUID uuid.UUID
	// SpeedLimitKbps 为 0 表示不限速
	SpeedLimitKbps uint32
	// DeviceLimit 为 0 表示不限设备数
	DeviceLimit uint32
	// ConnLimit 是这份订阅在一台节点机上同时打开的上游连接数上限（TCP 连接与 UDP 会话合计，同一面板的各入站共用），0 = 不限
	ConnLimit uint32
}

// FeatureConnLimit 是节点端认名单里 conn_limit 的能力名，与 pdnd `panel/types.go` 同值。
// 只在后台机器详情里说明、不设门：旧节点端忽略这个字段，照旧不限连接数。
const FeatureConnLimit = "conn_limit_v1"

// NodeRoster 是一个节点的完整名单。
type NodeRoster struct {
	NodeID uuid.UUID
	// Version 是内容哈希 "u1-" + 小写 hex：同样的用户集合（含限速、设备数）得到同样的版本，与节点、服务器无关
	Version string
	// Users 按 UID 升序，UID 不重复
	Users []RosterUser
}

// NodeConfigDoc 是下发给节点的一份生效配置文档（proto NodeConfig）。
type NodeConfigDoc struct {
	NodeID   uuid.UUID
	NodeType string
	// JSON 是配置文档（JSON 对象，键见 .agents/rules/pdnd-node-panel-config-keys.md）
	JSON []byte
	// SHA256 是 JSON 的 SHA-256 小写 hex；节点按它判断是否已应用
	SHA256 string
	// RuleSets 是文档 rule_sets 引用到的规则集（按摘要去重、排序），会话只补发节点还没有的（rule_sets.go）
	RuleSets []RuleSetData
	// Hold 为真：这个节点的文档暂缓（规则集要的数据还没备好），会话沿用它上一份文档、别的节点照常，节点照旧跑现有配置；
	// 只出现在 ServerConfigs 的结果里，JSON 为空
	Hold bool
}

// TrafficReport 是节点的一份流量上报（这台服务器各节点的增量）。
type TrafficReport struct {
	// ReportID 是节点给的幂等键：同一服务器同一 id 只入账一次，内容不同是错误（usagesvc.ErrTrafficReportConflict）
	ReportID string
	Entries  []TrafficEntry
}

// TrafficEntry 是一个节点上一个用户的增量字节数（实际字节，未乘倍率）。
// ChainCode 是入口链式的成员编号（走成员别名凭据的流量），0 是走入口本身或老节点不分编号；
// ChainGroup 是成员所属的链式组（编号只在组内单调，删组重建会重用，成员的稳定身份是组加编号），编号为 0 时为零值。
type TrafficEntry struct {
	NodeID           uuid.UUID
	UID              int64
	ChainGroup       uuid.UUID
	ChainCode        int
	Upload, Download uint64
}

// OnlineEntry 是一个节点上一个用户当前在线的来源 IP。
type OnlineEntry struct {
	NodeID uuid.UUID
	UID    int64
	IPs    []netip.Addr
}

// HostMetrics 是机器指标（整数口径，与 proto HostMetrics 同义）。
type HostMetrics struct {
	CPUBp                         uint32 // CPU 使用率，万分之一
	MemUsedBytes, MemTotalBytes   uint64
	DiskUsedBytes, DiskTotalBytes uint64
	Load1Cp, Load5Cp, Load15Cp    uint32 // 负载 × 100
	NetRxBytes, NetTxBytes        uint64 // 开机以来累计
	TCPConns                      uint32
	UptimeSec                     uint64
	// Partial 为真表示有的项没采到（取 0）
	Partial bool
	// 节点端进程自己的指标；ProcessRSSBytes 为 0 表示没采到（旧节点端、非 Linux），三项一起不记
	ProcessRSSBytes   uint64
	ProcessCPUBp      uint32 // 本进程占整机 CPU 的万分比，与 CPUBp 同口径
	ProcessGoroutines uint32
	// PeerLoss 是对端网段的重传增量（可选，旧节点不带）
	PeerLoss []PeerLoss
}

// RosterMembership 回答「最近真正发给这台服务器的两版名单（当前与上一版）里，节点 nodeID 有没有 uid」，由会话层按自己已下发的名单实现。
// 看两版是为了刚被摘掉的用户在摘掉前那个上报周期里用的流量照样扣（10-13 定）；名单短时间内连换几版时，
// 刚移出的 uid 另按时间留两个上报周期（session_roster.go removed）。
// 流量只扣名单内的 uid、在线 IP 只收名单内的 uid；名单外的条目照样留档，不扣费。
type RosterMembership interface {
	Has(nodeID uuid.UUID, uid int64) bool
}

// SessionControl 由会话管理实现：身份吊销、服务器删除后调 Tombstone，在线升级查会话事实与下发 Command.upgrade（upgrades.go）；
// 都在事务提交之后才调。
type SessionControl interface {
	// Tombstone 先给这台服务器的在途流发 Command.tombstone，再关闭它；没有在途流时什么也不做。
	Tombstone(serverID uuid.UUID, reason string)
	// TombstoneInstance 只给这台服务器下某一台机器的在途流发 Command.tombstone 再关闭；没有在途流时什么也不做。
	TombstoneInstance(serverID, instanceID uuid.UUID, reason string)
	// UpgradeSessions 返回这台服务器每台连着的机器的升级事实（主实例在前）；没有在途会话时为空。
	UpgradeSessions(serverID uuid.UUID) []fleetsvc.SessionUpgradeInfo
	// SendUpgrade 给这台服务器这台机器的在途会话排一条 Command.upgrade；没有在途会话、没协商 upgrade_v1、会话在结束中或队列满时返回 false。
	SendUpgrade(serverID, instanceID uuid.UUID, cmd fleetsvc.UpgradeCommand) bool
	// Transports 返回这台服务器各在途会话（按实例 id）实际走的通道（TransportGRPC 等）；没有在途会话返回空表。
	Transports(serverID uuid.UUID) map[uuid.UUID]string
	// TransportFacts 返回各在途机器的当前通道与已配置通道；只含在线会话。
	TransportFacts(serverID uuid.UUID) map[uuid.UUID]SessionTransportFacts
	// RenegotiateAccess 让访问留证的协商结果与新开关值对不上的在途会话重连（开关切换提交后调）。
	RenegotiateAccess(enabled bool)
	// ConfigChanged 让会话重算全部在线服务器的配置（进程内的数据源变了，如国家网段算好了）。
	ConfigChanged()
}

// UseSessions 只在启动装配时调用（不并发安全）。没装配时吊销只改库，在途流要等下一次建流校验才断。
func (s *Service) UseSessions(c SessionControl) { s.sessions = c }
