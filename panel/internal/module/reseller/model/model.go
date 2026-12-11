// Package model 是 reseller 模块的 GORM 结构体：只有字段和标签，表结构见迁移 00147_reseller.sql。
package model

import (
	"time"

	"github.com/google/uuid"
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
	Note        string   `gorm:"column:note"`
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
