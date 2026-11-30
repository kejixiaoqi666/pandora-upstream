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
}

// TableName 固定表名。
func (NodeGrant) TableName() string { return "node_grants" }
