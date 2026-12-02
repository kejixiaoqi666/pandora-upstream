package model

import (
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// NodeProduct 是 node_products 表的一行（2026-11-12 从 node 迁来）：独立节点商品（一个商品 = 一个节点，用户买了加进自己的订阅线路）。
type NodeProduct struct {
	ID               uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	PlanID           *uuid.UUID `gorm:"column:plan_id;type:uuid"`
	NodeID           uuid.UUID  `gorm:"column:node_id;type:uuid"`
	Name             string     `gorm:"column:name"`
	Description      string     `gorm:"column:description"`
	Status           string     `gorm:"column:status"`
	AllowNewPurchase bool       `gorm:"column:allow_new_purchase"`
	AllowRenewal     bool       `gorm:"column:allow_renewal"`
	SortOrder        int        `gorm:"column:sort_order"`
	TrafficBytes     *int64     `gorm:"column:traffic_bytes"` // 每月流量（字节，00183）；空 = 不限
	RowVersion       int64      `gorm:"column:row_version;default:1"`
	CreatedAt        time.Time  `gorm:"column:created_at;default:now()"`
	UpdatedAt        time.Time  `gorm:"column:updated_at;default:now()"`
}

// TableName 固定表名。
func (NodeProduct) TableName() string { return "node_products" }

// NodeProductPrice 是 node_product_prices 表的一行：商品的一个价格档（只追加，改价 = 归档旧档、新建一档）。
type NodeProductPrice struct {
	ID              uuid.UUID       `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	ProductID       uuid.UUID       `gorm:"column:product_id;type:uuid"`
	BillingInterval string          `gorm:"column:billing_interval"`
	IntervalCount   int             `gorm:"column:interval_count"`
	UnitAmount      decimal.Decimal `gorm:"column:unit_amount"`
	Status          string          `gorm:"column:status"`
	CreatedAt       time.Time       `gorm:"column:created_at;default:now()"`
	ArchivedAt      *time.Time      `gorm:"column:archived_at"`
}

// TableName 固定表名。
func (NodeProductPrice) TableName() string { return "node_product_prices" }
