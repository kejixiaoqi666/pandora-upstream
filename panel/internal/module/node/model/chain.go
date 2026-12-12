package model

import (
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// 服务器角色（servers.role，迁移 00158）：缺省落地；入口、出口只有手动选上才是。
const (
	ServerRoleLanding = "landing"
	ServerRoleEntry   = "entry"
	ServerRoleExit    = "exit"
)

// 入口到落地的链路协议（chain_groups.link_protocol）。
const (
	ChainLinkSS2022  = "ss2022"
	ChainLinkReality = "reality"
)

// ChainGroup 是 chain_groups 表的一行（迁移 00158）：一个入口节点一组，组下挂多个落地成员。
type ChainGroup struct {
	ID           uuid.UUID `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	Name         string    `gorm:"column:name"`
	EntryNodeID  uuid.UUID `gorm:"column:entry_node_id;type:uuid"`
	LinkProtocol string    `gorm:"column:link_protocol"`
	NextCode     int       `gorm:"column:next_code"`
	Enabled      bool      `gorm:"column:enabled"`
	// RouteEnabled 是路由总开关（迁移 00180）：打开时各成员选的路由组才生效（迁移 00181 起路由组选在成员上）。
	RouteEnabled bool      `gorm:"column:route_enabled"`
	RowVersion   int64     `gorm:"column:row_version;default:1"`
	CreatedAt    time.Time `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt    time.Time `gorm:"column:updated_at;autoUpdateTime"`
}

// TableName 固定表名。
func (ChainGroup) TableName() string { return "chain_groups" }

// ChainMember 是 chain_members 表的一行：组内一个落地。Code 组内唯一、只增不回收，与排序无关。
type ChainMember struct {
	ID      uuid.UUID `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	GroupID uuid.UUID `gorm:"column:group_id;type:uuid"`
	Code    int       `gorm:"column:code"`
	// LandingNodeID 是自己的落地节点；外部成员（迁移 00230）为零值，库里是 NULL。
	LandingNodeID uuid.UUID `gorm:"column:landing_node_id;type:uuid"`
	// ExternalOutbound 是外部落地的出站 JSON（{"type","settings"}），与 LandingNodeID 二选一；空 = 自己的落地。
	ExternalOutbound  *string         `gorm:"column:external_outbound;type:jsonb"`
	LinkNodeID        *uuid.UUID      `gorm:"column:link_node_id;type:uuid"`
	LinkPort          *int            `gorm:"column:link_port"`
	Name              *string         `gorm:"column:name"`
	TrafficRateFactor decimal.Decimal `gorm:"column:traffic_rate_factor;type:numeric(6,2)"`
	Enabled           bool            `gorm:"column:enabled"`
	SortOrder         int             `gorm:"column:sort_order"`
	// RouteGroupID 是这个落地选的路由组（迁移 00181，删路由组时置空）；空 = 不开路由，照旧全走落地。
	RouteGroupID *uuid.UUID `gorm:"column:route_group_id;type:uuid"`
	// RouteRulesOff 是这个落地关掉的所选路由组规则键（迁移 00182，库里 text[]），读出时由 repo 拼成逗号分隔；空 = 全开。
	RouteRulesOff string    `gorm:"column:route_rules_off;->"`
	RowVersion    int64     `gorm:"column:row_version;default:1"`
	CreatedAt     time.Time `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt     time.Time `gorm:"column:updated_at;autoUpdateTime"`
}

// TableName 固定表名。
func (ChainMember) TableName() string { return "chain_members" }

// ChainMemberUsage 是成员某一小时的用量汇总（chain_member_usage_hourly）。
type ChainMemberUsage struct {
	GroupID    uuid.UUID `gorm:"column:group_id;type:uuid"`
	MemberCode int       `gorm:"column:member_code"`
	Hour       time.Time `gorm:"column:hour"`
	Upload     int64     `gorm:"column:upload"`
	Download   int64     `gorm:"column:download"`
}

// TableName 固定表名。
func (ChainMemberUsage) TableName() string { return "chain_member_usage_hourly" }
