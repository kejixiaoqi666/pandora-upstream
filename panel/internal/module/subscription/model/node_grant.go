package model

import (
	"time"

	"github.com/google/uuid"
)

// NodeGrant 是 node_grants 表的一行：某个节点单独授权给某个用户（独立节点）。表的属主是 subscription（2026-11-12 由 node 迁来）。
type NodeGrant struct {
	ID     uuid.UUID `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	NodeID uuid.UUID `gorm:"column:node_id;type:uuid"`
	UserID uuid.UUID `gorm:"column:user_id;type:uuid"`
	// SubscriptionID 是这个节点绑定的那一份订阅（只有它的线路与名单里有这个节点，流量记在它上面）；为空 = 还没绑，不服务
	SubscriptionID *uuid.UUID `gorm:"column:subscription_id;type:uuid"`
	Source         string     `gorm:"column:source"`
	Status         string     `gorm:"column:status"`
	ExpiresAt      *time.Time `gorm:"column:expires_at"`
	Note           string     `gorm:"column:note"`
	OrderID        *uuid.UUID `gorm:"column:order_id;type:uuid"`
	CreatedBy      *uuid.UUID `gorm:"column:created_by;type:uuid"`
	CreatedAt      time.Time  `gorm:"column:created_at;default:now()"`
	UpdatedAt      time.Time  `gorm:"column:updated_at;default:now()"`
	RevokedAt      *time.Time `gorm:"column:revoked_at"`
	// TrafficLimit 是每月流量限额（字节，00183）；为空 = 不限，流量照旧记在所绑套餐上
	TrafficLimit *int64 `gorm:"column:traffic_limit"`
	// TrafficUsed 是本期已用（字节）
	TrafficUsed int64 `gorm:"column:traffic_used"`
	// TrafficAnchor 是计流量的锚点（购买时刻），每月按锚点 + n 个月清零；与 TrafficLimit 同空同不空
	TrafficAnchor *time.Time `gorm:"column:traffic_anchor"`
	// TrafficPeriodEnd 是本期结束，到点由周期任务清零并推到下一期
	TrafficPeriodEnd *time.Time `gorm:"column:traffic_period_end"`
}

// TableName 固定表名。
func (NodeGrant) TableName() string { return "node_grants" }
