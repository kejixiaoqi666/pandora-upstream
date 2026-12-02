package model

import (
	"time"

	"github.com/google/uuid"
)

// PullDaily 是 guard_pull_daily 的一行：一个用户一天（北京时间）的订阅拉取汇总。
type PullDaily struct {
	UserID   uuid.UUID `gorm:"column:user_id;primaryKey"`
	Day      time.Time `gorm:"column:day;primaryKey"`
	Pulls    int       `gorm:"column:pulls"`
	Failures int       `gorm:"column:failures"`
	IPs      int       `gorm:"column:ips"`
}

// TableName 固定表名。
func (PullDaily) TableName() string { return "guard_pull_daily" }

// RuleHit 是 guard_rule_hits 的一行：账号命中某条行为规则的当前状态。
type RuleHit struct {
	UserID    uuid.UUID `gorm:"column:user_id;primaryKey"`
	RuleCode  string    `gorm:"column:rule_code;primaryKey"`
	Score     int       `gorm:"column:score"`
	Evidence  string    `gorm:"column:evidence;type:jsonb"`
	FirstSeen time.Time `gorm:"column:first_seen"`
	LastSeen  time.Time `gorm:"column:last_seen"`
}

// TableName 固定表名。
func (RuleHit) TableName() string { return "guard_rule_hits" }

// Verdict 是 guard_verdicts 的一行：账号级判定与人工复核标记。
type Verdict struct {
	UserID        uuid.UUID  `gorm:"column:user_id;primaryKey"`
	Verdict       string     `gorm:"column:verdict"`
	Score         int        `gorm:"column:score"`
	Rules         int        `gorm:"column:rules"`
	Strong        bool       `gorm:"column:strong"`
	UpdatedAt     time.Time  `gorm:"column:updated_at"`
	Review        *string    `gorm:"column:review"`
	ReviewedAt    *time.Time `gorm:"column:reviewed_at"`
	ReviewedUntil *time.Time `gorm:"column:reviewed_until"`
}

// TableName 固定表名。
func (Verdict) TableName() string { return "guard_verdicts" }

// SubRuleHit 是 guard_sub_rule_hits 的一行：分销订阅命中某条行为规则的当前状态。
type SubRuleHit struct {
	SubscriptionID uuid.UUID `gorm:"column:subscription_id;primaryKey"`
	OwnerUserID    uuid.UUID `gorm:"column:owner_user_id"`
	RuleCode       string    `gorm:"column:rule_code;primaryKey"`
	Score          int       `gorm:"column:score"`
	Evidence       string    `gorm:"column:evidence;type:jsonb"`
	FirstSeen      time.Time `gorm:"column:first_seen"`
	LastSeen       time.Time `gorm:"column:last_seen"`
}

// TableName 固定表名。
func (SubRuleHit) TableName() string { return "guard_sub_rule_hits" }

// SubVerdict 是 guard_sub_verdicts 的一行：分销订阅级判定与人工复核标记。
type SubVerdict struct {
	SubscriptionID uuid.UUID  `gorm:"column:subscription_id;primaryKey"`
	OwnerUserID    uuid.UUID  `gorm:"column:owner_user_id"`
	Verdict        string     `gorm:"column:verdict"`
	Score          int        `gorm:"column:score"`
	Rules          int        `gorm:"column:rules"`
	Strong         bool       `gorm:"column:strong"`
	UpdatedAt      time.Time  `gorm:"column:updated_at"`
	Review         *string    `gorm:"column:review"`
	ReviewedAt     *time.Time `gorm:"column:reviewed_at"`
	ReviewedUntil  *time.Time `gorm:"column:reviewed_until"`
}

// TableName 固定表名。
func (SubVerdict) TableName() string { return "guard_sub_verdicts" }

// Case 是 guard_cases 的一行。
type Case struct {
	ID        uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	UserID    uuid.UUID  `gorm:"column:user_id"`
	Status    string     `gorm:"column:status"`
	Title     string     `gorm:"column:title"`
	Note      string     `gorm:"column:note"`
	OpenedBy  *uuid.UUID `gorm:"column:opened_by"`
	OpenedAt  time.Time  `gorm:"column:opened_at;autoCreateTime"`
	UpdatedAt time.Time  `gorm:"column:updated_at"`
	ClosedAt  *time.Time `gorm:"column:closed_at"`
	Revision  int        `gorm:"column:revision"`
}

// TableName 固定表名。
func (Case) TableName() string { return "guard_cases" }

// CaseSnapshot 是 guard_case_snapshots 的一行：冻结的证据，只追加。
type CaseSnapshot struct {
	ID       uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	CaseID   uuid.UUID  `gorm:"column:case_id"`
	TakenAt  time.Time  `gorm:"column:taken_at;autoCreateTime"`
	TakenBy  *uuid.UUID `gorm:"column:taken_by"`
	Evidence string     `gorm:"column:evidence;type:jsonb"`
	SHA256   []byte     `gorm:"column:sha256"`
}

// TableName 固定表名。
func (CaseSnapshot) TableName() string { return "guard_case_snapshots" }
