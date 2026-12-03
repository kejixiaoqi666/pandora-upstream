package model

import (
	"time"

	"github.com/google/uuid"
)

// 内鬼组事件的两种动作：入组、移出。账号是否在组看他最后一条事件。
const (
	InsiderActionAdd    = "add"
	InsiderActionRemove = "remove"
)

// InsiderAccountEvent 是 guard_insider_account_events（00174）的一行：入组或移出内鬼组的一次记录，只追加。
// 先后以 ID 为准（加锁后才分配），CreatedAt 只作展示。
type InsiderAccountEvent struct {
	ID        int64      `gorm:"column:id;primaryKey;->"`
	UserID    uuid.UUID  `gorm:"column:user_id;type:uuid"`
	Action    string     `gorm:"column:action"`
	Reason    string     `gorm:"column:reason"`
	CreatedBy *uuid.UUID `gorm:"column:created_by;type:uuid"`
	CreatedAt time.Time  `gorm:"column:created_at;->"`
}

// TableName 固定表名。
func (InsiderAccountEvent) TableName() string { return "guard_insider_account_events" }
