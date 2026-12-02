// Package repo 是 support 模块唯一使用 GORM 的数据访问层：工单、工单消息、快捷回复。
package repo

import (
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/support/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

// Repo 是 support 相关表的 GORM 访问入口。
type Repo struct{ d *db.DB }

// New 构造 Repo。
func New(d *db.DB) *Repo { return &Repo{d: d} }

var (
	// ErrDuplicate 表示唯一约束冲突。
	ErrDuplicate = errors.New("support: 唯一约束冲突")
	// ErrForeignKey 表示外键约束冲突。
	ErrForeignKey = errors.New("support: 外键约束冲突")
	// ErrCheck 表示 CHECK 约束不满足。
	ErrCheck = errors.New("support: CHECK 约束不满足")
	// ErrAppendOnly 表示只追加或禁删的表被改写（触发器的 restrict_violation 23001）。
	ErrAppendOnly = errors.New("support: 只追加或禁删的表被改写")
)

// constraintErrs 把约束违例翻译成本模块哨兵（统一做法见 internal/pkg/db/constraint.go）。
var constraintErrs = db.ConstraintErrors{ByCode: map[string]error{
	db.CodeUnique:     ErrDuplicate,
	db.CodeForeignKey: ErrForeignKey,
	db.CodeCheck:      ErrCheck,
	db.CodeRestrict:   ErrAppendOnly,
}}

// mapErr 把约束违例翻译成本模块哨兵，并包住原错误。
func mapErr(err error) error { return constraintErrs.Map(err) }

// now 返回写库用的当前时刻（UTC、截到微秒）。
func now() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

// TicketRow 是列表读出的一行：工单本身加消息统计。
type TicketRow struct {
	model.Ticket
	// MessageCount 是消息条数（门户只数非内部备注，后台数全部）
	MessageCount int `gorm:"column:message_count"`
	// LastReplyAt 是最后一条（同上口径）消息的时间，没有消息时为建单时间
	LastReplyAt time.Time `gorm:"column:last_reply_at"`
	// LastAuthorKind 是最后一条非内部备注、非系统消息的作者类型，没有时为空串（只后台队列填）
	LastAuthorKind string `gorm:"column:last_author_kind"`
}

// QueueFilter 是后台队列的筛选。零值字段不参与筛选。
type QueueFilter struct {
	// Statuses 非空时只取这些状态
	Statuses []string
	Priority string
	Category string
	// Query 非空时按工单号、标题包含匹配，或提单人在 UserIDs 里
	Query   string
	UserIDs []uuid.UUID
	// OnlyBreached 只取首次响应已超时且未响应、未解决未关闭的（以 Now 为准）
	OnlyBreached bool
	// AwaitingAgent 只取未解决且等客服处理的（最后一条公开消息不是客服发的）
	AwaitingAgent bool
	// Recent 为真时按最后一条消息时间倒序（已解决、全部、搜索用），缺省是升级优先再按优先级、建单时间
	Recent bool
	Now    time.Time
	Limit  int
	Offset int
}

// Escalated 是 SLA 升级里被改动的一张工单。
type Escalated struct {
	ID             uuid.UUID `gorm:"column:id"`
	UserID         uuid.UUID `gorm:"column:user_id"`
	BeforeStatus   string    `gorm:"column:before_status"`
	BeforePriority string    `gorm:"column:before_priority"`
	Priority       string    `gorm:"column:priority"`
}
