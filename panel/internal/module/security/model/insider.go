package model

import (
	"time"

	"github.com/google/uuid"
)

// Insider 是 guard_insiders 的一行：后台独立的内鬼邮箱 / 内鬼 IP 记录，只增不删。
type Insider struct {
	ID        uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	Kind      string     `gorm:"column:kind"`
	Value     string     `gorm:"column:value"`
	Label     string     `gorm:"column:label"`
	Note      string     `gorm:"column:note"`
	CreatedBy *uuid.UUID `gorm:"column:created_by;type:uuid"`
	CreatedAt time.Time  `gorm:"column:created_at;autoCreateTime"`
}

// TableName 固定表名。
func (Insider) TableName() string { return "guard_insiders" }
