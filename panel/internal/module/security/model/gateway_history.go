package model

import (
	"time"

	"github.com/google/uuid"
)

// GatewayHistory 是隔离于实时防御的网关历史，证据按独立 AAD 封存。
type GatewayHistory struct {
	SourceID      string     `gorm:"column:source_id;primaryKey"`
	BatchID       uuid.UUID  `gorm:"column:batch_id"`
	Kind          string     `gorm:"column:kind"`
	At            time.Time  `gorm:"column:at"`
	RequestID     *string    `gorm:"column:request_id"`
	UserID        *uuid.UUID `gorm:"column:user_id"`
	IP            string     `gorm:"column:ip"`
	SourceQuality string     `gorm:"column:source_quality"`
	Summary       string     `gorm:"column:summary"`
	Evidence      []byte     `gorm:"column:evidence"`
	SHA256        []byte     `gorm:"column:sha256"`
	ImportedAt    time.Time  `gorm:"column:imported_at;autoCreateTime"`
}

// TableName 固定表名。
func (GatewayHistory) TableName() string { return "guard_gateway_history" }
