// Package model 是 reseller 模块的 GORM 结构体：只有字段和标签，表结构见迁移 00147_reseller.sql。
package model

import (
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Application 是 reseller_applications 表的一行（分销申请；只追加，审核时改状态）。
type Application struct {
	ID             uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	UserID         uuid.UUID  `gorm:"column:user_id;type:uuid"`
	Contact        string     `gorm:"column:contact"`
	Channel        string     `gorm:"column:channel"`
	ExpectedVolume string     `gorm:"column:expected_volume"`
	Status         string     `gorm:"column:status"`
	ReviewedBy     *uuid.UUID `gorm:"column:reviewed_by;type:uuid"`
	ReviewedAt     *time.Time `gorm:"column:reviewed_at"`
	RejectReason   *string    `gorm:"column:reject_reason"`
	CreatedAt      time.Time  `gorm:"column:created_at;autoCreateTime"`
}

// TableName 固定表名。
func (Application) TableName() string { return "reseller_applications" }

// Reseller 是 resellers 表的一行（审核通过的分销商）。
type Reseller struct {
	UserID    uuid.UUID `gorm:"column:user_id;type:uuid;primaryKey"`
	Status    string    `gorm:"column:status"`
	BrandName string    `gorm:"column:brand_name"`
	// TelegramURL 是分销商的 TG 群链接（00216），空串 = 导入页不显示「一键加入 TG 群」
	TelegramURL string `gorm:"column:telegram_url"`
	// CustomLines 是分销商的自定义线路（00228）：他卖出的订阅里多出的同名占位节点，空 = 不加
	CustomLines []string `gorm:"column:custom_lines;type:jsonb;serializer:json"`
	// Tagline、Intro 是品牌简介与介绍（00231）：他卖出的订阅的导入页显示，空 = 不显示
	Tagline string `gorm:"column:tagline"`
	Intro   string `gorm:"column:intro"`
	Note    string `gorm:"column:note"`
	// DiscountBP 是专属折扣（万分比，00150）；nil = 跟后台统一折扣
	DiscountBP *int `gorm:"column:discount_bp"`
	// DailyLimit 是专属每天上限（份，00193）；nil = 跟后台统一上限
	DailyLimit *int       `gorm:"column:daily_limit"`
	ApprovedBy *uuid.UUID `gorm:"column:approved_by;type:uuid"`
	ApprovedAt time.Time  `gorm:"column:approved_at"`
	UpdatedAt  time.Time  `gorm:"column:updated_at"`
}

// TableName 固定表名。
func (Reseller) TableName() string { return "resellers" }

// GiftCardBatch 是 reseller_gift_card_batches 表的一行（一次开卡，00231）。
type GiftCardBatch struct {
	PayOnRedeem bool
	ID          uuid.UUID       `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	ResellerID  uuid.UUID       `gorm:"column:reseller_id;type:uuid"`
	PlanID      uuid.UUID       `gorm:"column:plan_id;type:uuid"`
	PriceID     uuid.UUID       `gorm:"column:price_id;type:uuid"`
	Count       int             `gorm:"column:count"`
	UnitPrice   decimal.Decimal `gorm:"column:unit_price"`
	Total       decimal.Decimal `gorm:"column:total"`
	CreatedAt   time.Time       `gorm:"column:created_at;autoCreateTime"`
}

// TableName 固定表名。
func (GiftCardBatch) TableName() string { return "reseller_gift_card_batches" }

// GiftCard 是 reseller_gift_cards 表的一行（一张分销礼品卡，一卡一份待激活的分销订阅）。
type GiftCard struct {
	ShopManaged    bool
	RetryHash      []byte
	PayOnRedeem    bool
	ID             uuid.UUID       `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	ResellerID     uuid.UUID       `gorm:"column:reseller_id;type:uuid"`
	BatchID        uuid.UUID       `gorm:"column:batch_id;type:uuid"`
	SubscriptionID uuid.UUID       `gorm:"column:subscription_id;type:uuid"`
	CodeHash       []byte          `gorm:"column:code_hash"`
	CodeSealed     []byte          `gorm:"column:code_sealed"`
	CodeTail       string          `gorm:"column:code_tail"`
	UnitPrice      decimal.Decimal `gorm:"column:unit_price"`
	RevealedAt     *time.Time      `gorm:"column:revealed_at"`
	RedeemedAt     *time.Time      `gorm:"column:redeemed_at"`
	VoidedAt       *time.Time      `gorm:"column:voided_at"`
	HolderIDHash   []byte          `gorm:"column:holder_id_hash"`
	HolderIDSealed []byte          `gorm:"column:holder_id_sealed"`
	HolderSecret   *string         `gorm:"column:holder_secret"`
	CreatedAt      time.Time       `gorm:"column:created_at;autoCreateTime"`
}

// TableName 固定表名。
func (GiftCard) TableName() string { return "reseller_gift_cards" }
