package service

// 服务器与节点后台编排的对外类型与共用的错误构造。
// 对外方法的参数与返回值只用这里的类型，不暴露 model。

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ---------------------------------------------------------------------------
// 服务器
// ---------------------------------------------------------------------------

// Server 是后台读到的一台服务器（含名下节点计数）。
type Server struct {
	ID           uuid.UUID
	Name         string
	Status       string
	StatusReason *string
	RowVersion   int64
	// RegionCode 是地区的两位代码（认不出为 nil），City 是城市（没有为空串）；规整口径见 server_region.go
	RegionCode   *string
	City         string
	Hostname     *string
	DDNSHost     *string
	PublicIPv4   *string
	PublicIPv6   *string
	PrivateIPv4  *string
	Architecture *string
	OSName       *string
	AgentVersion *string
	// BinarySHA256 是节点端自报的程序摘要（hex）；没连过为 nil
	BinarySHA256    *string
	LastHeartbeatAt *time.Time
	// HeartbeatOnline：status = ready 且最近心跳在 NodeStaleAfter 之内
	HeartbeatOnline bool
	// Transport 是在途会话实际走的通道（TransportGRPC / TransportWebSocket / TransportHTTPS；多台机器时主实例优先）；没有在途会话为空
	Transport string
	// ConfiguredTransports 是在线节点自报已配置的通道；离线为空，不能把历史配置当在线事实。
	ConfiguredTransports []string
	// Enrolled：服务器有有效接入身份（HasActiveIdentity 口径：active 且没过期），节点「上线」要求它为 true
	Enrolled      bool
	CPUCores      *int
	MemoryMB      *int
	DiskGB        *int
	CapacityNodes int
	Notes         *string
	// NodeCount 是名下未删除的节点数（含已退役）
	NodeCount int
	// ActiveNodeCount 是名下 serving_status = active 的节点数
	ActiveNodeCount int
	// ServingNodeCount 是在役且服务器见过心跳的节点数；NeverSeenNodeCount 是在役但服务器从没心跳的节点数
	ServingNodeCount   int
	NeverSeenNodeCount int
	CreatedAt          time.Time
	UpdatedAt          time.Time
	// 以下取自最新一个指标点（node_metrics）；没有点时全为 nil。MB、GB 按 1024 进制整除
	CPUBp       *int
	MemUsedMB   *int64
	MemTotalMB  *int64
	DiskUsedGB  *int64
	DiskTotalGB *int64
	MetricsAt   *time.Time
	// Upgrade 是这台现在能不能在线升级（upgrades.go 的 upgradeBlock）；LastUpgrade 是最近一次升级任务，没有为 nil
	Upgrade     fleetsvc.ServerUpgradeOption
	LastUpgrade *fleetsvc.ServerUpgradeJob
}

// ServerFilter 是服务器列表的筛选：Status 为空不筛；Query 按名称、主机名子串（不分大小写）。
type ServerFilter struct {
	Status string
	Query  string
}

// ServerInput 是新建服务器的输入；空串表示不填。CapacityNodes 为 0 取缺省 32。
// 地区：给了 RegionCode 或 City（非 nil）以它们为准，否则从 Region 文本识别（serverRegionResolve）。
type ServerInput struct {
	Name          string
	Region        string
	RegionCode    *string
	City          *string
	Hostname      string
	DDNSHost      string
	PublicIPv4    string
	PublicIPv6    string
	PrivateIPv4   string
	Architecture  string
	OSName        string
	CapacityNodes int
	Notes         string
}

// ServerPatch 是改服务器的输入：nil = 不改，空串 = 清空（Name 不能清空）。
// 地区同 ServerInput：RegionCode / City 给了以它们为准（没给的那个沿用原值），否则看 Region 文本。
type ServerPatch struct {
	RowVersion    int64
	Name          *string
	Region        *string
	RegionCode    *string
	City          *string
	Hostname      *string
	DDNSHost      *string
	PublicIPv4    *string
	PublicIPv6    *string
	PrivateIPv4   *string
	Architecture  *string
	OSName        *string
	CapacityNodes *int
	Notes         *string
}

// ---------------------------------------------------------------------------
// 节点：写接口
// ---------------------------------------------------------------------------

// AdminNode 是节点写接口（建、改、绑定、上线、退役）回的节点；ProtocolConfig 已抹掉敏感值。
type AdminNode struct {
	ID                    uuid.UUID
	NodeNo                int64
	RowVersion            int64
	Name                  string
	ServerID              *uuid.UUID
	AllowStandaloneSale   bool
	RelayOnly             bool
	PoolIDs               []uuid.UUID
	ServingStatus         string
	NodeType              *string
	ServerHost            *string
	ServerPort            *int
	TrafficRate           decimal.Decimal
	DisplayName           *string
	CountryCode           *string
	ProtocolConfig        json.RawMessage
	ProtocolSchemaVersion int
	ConfigValidatedAt     *time.Time
	SortOrder             int
	CreatedAt             time.Time
	UpdatedAt             time.Time
	// Tags 是规范化后的标签，永不为 nil
	Tags []string
	// Traffic 是每周期流量上限与本周期用量
	Traffic NodeTrafficLimit
	// SpeedLimitKbps 是节点级限速（每个用户在该节点的速度上限，kbps），nil = 不限
	SpeedLimitKbps *int
	// RateSchedule 是时段倍率（按开始时刻升序），永不为 nil
	RateSchedule []RateRangeInput
	// Warnings 是只提示、不拒绝的说明（保留端口、存量协议不满足现行规则、上线后不服务任何人）；没有时为 nil
	Warnings []string
}

// NodeTrafficLimit 是节点的每周期流量上限与本周期用量（迁移 00045）。LimitBytes 为 nil 不限；ResetDay 为 nil 不自动重置；
// UsedBytes 是本周期实际字节（不乘倍率）；ResetAt 是本周期用量起算时刻；ExceededAt 非空 = 已超限、停止下发。
type NodeTrafficLimit struct {
	LimitBytes *int64
	ResetDay   *int
	UsedBytes  int64
	ResetAt    time.Time
	ExceededAt *time.Time
}

// NodeInput 是新建节点的输入。TrafficRate 为 nil 取 1.00；PoolIDs 为空不划池（节点可同时属于多个权限组）。
// ServerID 为 nil = 暂不绑定服务器（节点先作为配置存着，上线前再绑定）；没绑服务器时端口、地址都可以先空着。
// Tags、TrafficLimitBytes、TrafficResetDay、TrafficRateSchedule 都可不给（没有标签、不限、不自动重置、没有时段倍率）。
type NodeInput struct {
	Name           string
	ServerID       *uuid.UUID
	PoolIDs        []uuid.UUID
	NodeType       string
	ServerHost     string
	ServerPort     int
	TrafficRate    *decimal.Decimal
	DisplayName    string
	CountryCode    string
	ProtocolConfig json.RawMessage
	SortOrder      int

	Tags                []string
	TrafficLimitBytes   *int64
	TrafficResetDay     *int
	SpeedLimitKbps      *int
	TrafficRateSchedule []RateRangeInput
}

// OptionalInt64 区分「没给」与「给了 null」：Set 为 false 不改；Set 且 Value 为 nil 表示清空。
type OptionalInt64 struct {
	Set   bool
	Value *int64
}

// OptionalInt 区分「没给」与「给了 null」：Set 为 false 不改；Set 且 Value 为 nil 表示清空。
type OptionalInt struct {
	Set   bool
	Value *int
}

// OptionalString 区分「没给」与「给了 null」：Set 为 false 不改；Set 且 Value 为 nil 或空串表示清空。
type OptionalString struct {
	Set   bool
	Value *string
}

// NodePatch 是改节点的输入：指针为 nil = 不改；ProtocolConfig 为 nil = 不改（给了就整体替换）。
type NodePatch struct {
	RowVersion          int64
	Name                *string
	PoolIDs             *[]uuid.UUID // nil = 不改；给了就整体替换（空 = 清空）
	NodeType            *string
	ServerHost          *string
	ServerPort          *int
	TrafficRate         *decimal.Decimal
	DisplayName         *string
	CountryCode         OptionalString
	AllowStandaloneSale *bool
	RelayOnly           *bool
	ProtocolConfig      json.RawMessage

	// Tags 为 nil 不改，给了就整体替换（空切片 = 清空）
	Tags *[]string
	// TrafficLimitBytes / TrafficResetDay：Set 且 Value 为 nil = 不限 / 不自动重置
	TrafficLimitBytes OptionalInt64
	TrafficResetDay   OptionalInt
	// SpeedLimitKbps：Set 且 Value 为 nil = 不限
	SpeedLimitKbps OptionalInt
	// TrafficRateSchedule 为 nil 不改，给了就整体替换（空切片 = 清空）
	TrafficRateSchedule *[]RateRangeInput
}

// NodeOrderItem 是排序的一项。
type NodeOrderItem struct {
	ID         uuid.UUID
	RowVersion int64
	SortOrder  int
}

// NodeVersionRef 是带乐观锁版本的节点引用。
type NodeVersionRef struct {
	ID         uuid.UUID
	RowVersion int64
}

// NodeStatusBatch 是批量改服务状态的输入：整批有一条不合法就整批 409，不做部分更新。
type NodeStatusBatch struct {
	Items         []NodeVersionRef
	ServingStatus string
	Reason        string
}

// NodeBatchEdit 是批量修改节点（#50）：Items 带乐观锁版本；Set 里给了的字段才改。整批一个事务，
// 对每个节点走与单个 PATCH 相同的校验与纪元（patchNodeTx）；ServingStatus 非空时先按 BatchNodeStatus 的口径改状态。
// 任一节点不合法整批回滚，错误里带是哪个节点、哪个字段。
type NodeBatchEdit struct {
	Items  []NodeVersionRef
	Set    NodeBatchFields
	Reason string
}

// NodeBatchFields 是批量修改可改的字段（与 Xboard batchUpdate 取交集后再加本项目的上限、标签、时段倍率）：
// 池、倍率、标签、服务状态、流量上限与重置日、时段倍率。语义与 NodePatch 的同名字段相同；全都没给回 422。
type NodeBatchFields struct {
	PoolIDs             *[]uuid.UUID // nil = 不改；给了就整体替换（空 = 清空）
	TrafficRate         *decimal.Decimal
	Tags                *[]string
	ServingStatus       string
	TrafficLimitBytes   OptionalInt64
	TrafficResetDay     OptionalInt
	TrafficRateSchedule *[]RateRangeInput
	// RouteGroupsAdd、RouteGroupsRemove：把节点加入 / 移出这些路由组（各节点原有的其他组不动），逐个走 SetNodeRouteGroups。
	RouteGroupsAdd    []uuid.UUID
	RouteGroupsRemove []uuid.UUID
}

// RealityKeypair 是新生成的一对 REALITY 密钥与一个随机 short_id（私钥只在这一次返回）。
type RealityKeypair struct {
	PrivateKey string
	PublicKey  string
	ShortID    string
}

// ---------------------------------------------------------------------------
// 节点：列表与详情
// ---------------------------------------------------------------------------

// NodeQuery 是后台节点列表的筛选与分页。
type NodeQuery struct {
	// IncludeRetired 只在 State 为空时生效：State 给了就由它决定含不含已退役
	IncludeRetired bool
	// State：all（不含已退役）/ online / offline / disabled / retired；空串不筛
	State string
	// Search 在名称、展示名、服务器名、国家、协议、地址、编号里按子串找（不分大小写），最长 120 字
	Search string
	// Tag 非空时只列带这个标签的节点（精确匹配规范化后的标签）
	Tag string
	// ID 非空时只取这一个节点，并带上 Detail
	ID     *uuid.UUID
	Limit  int
	Offset int
}

// ApplyFailure 是最近一次配置应用失败。
type ApplyFailure struct {
	Phase  string
	Detail string
	At     time.Time
}

// NodeCertState 是后台看到的节点证书状态（节点端心跳报的，迁移 00061）。
type NodeCertState struct {
	Identifier  *string
	NotAfter    *time.Time
	ErrorCode   *string
	ErrorDetail *string
	NextAttempt *time.Time
	ReportedAt  time.Time
}

// NodeRealityState 是后台看到的 REALITY 目标站自测结果（节点端心跳报的，迁移 00124）。
type NodeRealityState struct {
	CheckedAt time.Time
	// ErrorCode：dial_failed / tls_failed / not_tls13 / timeout / unknown；nil = 成功
	ErrorCode   *string
	TLS13       bool
	HybridOK    bool
	Group       int
	H2          bool
	HandshakeMS int
}

// NodeRow 是后台节点列表的一行。在线、流量、指标、身份序号、授权套餐按当前页批量取，不逐行查。
type NodeRow struct {
	ID                  uuid.UUID
	NodeNo              int64
	RowVersion          int64
	Name                string
	ServingStatus       string
	ServerID            *uuid.UUID
	AllowStandaloneSale bool
	RelayOnly           bool
	ServerName          *string
	Pools               []NodePoolRef
	// 以下取自所在服务器（心跳与主机信息是服务器级的）
	AgentVersion    *string
	Hostname        *string
	PublicIPv4      *string
	CPUCores        *int
	MemoryMB        *int
	DiskGB          *int
	LastHeartbeatAt *time.Time
	// Stale：服务器从没心跳或心跳超过 NodeStaleAfter
	Stale bool
	// Delivered / DeliveryNote：这个节点现在会不会出现在用户订阅里、为什么
	Delivered    bool
	DeliveryNote string
	CreatedAt    time.Time
	NodeType     *string
	ServerHost   *string
	ServerPort   *int
	DisplayName  *string
	CountryCode  *string
	// City 是所在服务器的城市：只在服务器的地区代码与节点的 CountryCode 相同时给（落地国家与机房一致才说得上城市），否则空串
	City      string
	SortOrder int
	// EffectiveState：'' / applied / pending / failed。pending = 节点已应用的配置摘要与面板现在为它算出的文档摘要不同；
	// 新设计没有代数（generation），只比 SHA-256
	EffectiveState    string
	LastApplyFailure  *ApplyFailure
	RuntimeStatus     *string
	RuntimeReason     *string
	RuntimeStateAt    *time.Time
	RuntimeReasonNode *string
	// Cert 是节点端报过的入站证书状态；nil = 节点端没报过（不用证书、旧节点端或还没心跳）
	Cert *NodeCertState
	// RealityTarget 是节点端报的 REALITY 目标站自测；nil = 没报（不是 REALITY、旧节点端或还没测完）
	RealityTarget    *NodeRealityState
	DeliveryDegraded bool
	// OnlineUsers、OnlineIPs、TrafficBytes24h 来自 NodeLiveStats；没有数据为 0
	OnlineUsers     int
	OnlineIPs       int
	TrafficBytes24h int64
	// CPUPercent、MemPercent、MetricsAt 取所在服务器最新一个指标点；没有点为 nil
	CPUPercent *float64
	MemPercent *float64
	MetricsAt  *time.Time
	// IdentitySerial 是所在服务器当前 active 身份的 seq；没有为 nil
	IdentitySerial *int64
	// Movable：能不能改绑 / 解绑服务器（nodeMovableState：草稿或已停用；在役要先停用，已退役不行）
	Movable bool
	// GrantedPlans 是绑定了节点所在池的套餐名（去重、升序），永不为 nil
	GrantedPlans []string
	// Tags 是节点标签，永不为 nil
	Tags []string
	// Traffic 是每周期流量上限与本周期用量
	Traffic NodeTrafficLimit
	// SpeedLimitKbps 是节点级限速（每个用户在该节点的速度上限，kbps），nil = 不限
	SpeedLimitKbps *int
	// RateSchedule 是时段倍率（按开始时刻升序），永不为 nil
	RateSchedule []RateRangeInput
	// RelayCount 是挂在这个节点下的中转条目数（含停用的）
	RelayCount int
	// ECHEnabled 是节点有当前 ECH 密钥（是否真的生效还要看协议，见节点的 ECH 详情）
	ECHEnabled bool
	// Detail 只在 NodeQuery.ID 非空（单取）时填
	Detail *NodeDetail
}

// NodeDetail 是单取时才带的编辑字段；ProtocolConfig 已抹掉敏感值。
type NodeDetail struct {
	TrafficRate           decimal.Decimal
	ProtocolConfig        json.RawMessage
	ProtocolSchemaVersion int
	ConfigValidatedAt     *time.Time
	// Warnings 是存量协议配置不满足现行规则的提示；没有时为 nil
	Warnings []string
}

// NodeStaleAfter 是后台「失联」的判定：服务器心跳超过它即视为失联（列表的 stale、筛选 online / offline）。
const NodeStaleAfter = 90 * time.Second

// ---------------------------------------------------------------------------
// 共用的错误
// ---------------------------------------------------------------------------

// nodeVersionConflict 是节点乐观锁冲突。
func nodeVersionConflict(current int64) error {
	return &errs.Error{Code: errs.Conflict, Message: "节点已被其他管理员修改，请刷新后重试",
		Fields: map[string]string{"row_version": fmt.Sprintf("current=%d", current)}}
}

// serverVersionConflict 是服务器乐观锁冲突。
func serverVersionConflict(current int64) error {
	return &errs.Error{Code: errs.Conflict, Message: "服务器已被其他管理员修改，请刷新后重试",
		Fields: map[string]string{"row_version": fmt.Sprintf("current=%d", current)}}
}

// inventoryConflict 是带自定义中文文案的 409。
func inventoryConflict(message string) error { return errs.Newf(errs.Conflict, message) }

// inventoryInvalid 是单个字段的 422。
func inventoryInvalid(field, message string) error {
	return errs.Invalid(map[string]string{field: message})
}

// NodePoolRef 是节点所属的一个权限组（列表展示用）。
type NodePoolRef struct {
	ID     uuid.UUID
	Name   string
	Status string
}
