package model

import (
	"time"

	"github.com/google/uuid"
)

// 观察组成员事件的三种动作：入组（含换组）、放回、升内鬼组。订阅在哪组看它最后一条事件。
const (
	WatchActionJoin    = "join"
	WatchActionRelease = "release"
	WatchActionPromote = "promote"
)

// WatchGroup 是 guard_watch_groups（00213）的一行：一个观察组。只能关、不能删。
type WatchGroup struct {
	ID        int64      `gorm:"column:id;primaryKey;->"`
	Name      string     `gorm:"column:name"`
	Note      string     `gorm:"column:note"`
	ClosedAt  *time.Time `gorm:"column:closed_at"`
	CreatedBy *uuid.UUID `gorm:"column:created_by;type:uuid"`
	CreatedAt time.Time  `gorm:"column:created_at;->"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
}

// TableName 固定表名。
func (WatchGroup) TableName() string { return "guard_watch_groups" }

// WatchBait 是 guard_watch_group_baits（00213）的一行：组内订阅拉到的线路里，真地址 RealHost 换成诱饵地址。
// BaitPort 为空时端口不变。RealHost 存小写。
type WatchBait struct {
	GroupID  int64  `gorm:"column:group_id;primaryKey"`
	RealHost string `gorm:"column:real_host;primaryKey"`
	BaitHost string `gorm:"column:bait_host"`
	BaitPort *int   `gorm:"column:bait_port"`
}

// TableName 固定表名。
func (WatchBait) TableName() string { return "guard_watch_group_baits" }

// WatchMemberEvent 是 guard_watch_member_events（00213）的一行，只追加。GroupID 只在入组时有值。
// 先后以 ID 为准（加锁后才分配），CreatedAt 只作展示。
type WatchMemberEvent struct {
	ID             int64      `gorm:"column:id;primaryKey;->"`
	SubscriptionID uuid.UUID  `gorm:"column:subscription_id;type:uuid"`
	UserID         uuid.UUID  `gorm:"column:user_id;type:uuid"`
	GroupID        *int64     `gorm:"column:group_id"`
	Action         string     `gorm:"column:action"`
	Reason         string     `gorm:"column:reason"`
	CreatedBy      *uuid.UUID `gorm:"column:created_by;type:uuid"`
	CreatedAt      time.Time  `gorm:"column:created_at;->"`
}

// TableName 固定表名。
func (WatchMemberEvent) TableName() string { return "guard_watch_member_events" }
