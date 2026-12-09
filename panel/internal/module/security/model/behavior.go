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

// Verdict 是 guard_verdicts 的一行：账号级判定、Guard v2 三轨分数与人工复核标记。
type Verdict struct {
	UserID               uuid.UUID  `gorm:"column:user_id;primaryKey"`
	Verdict              string     `gorm:"column:verdict"`
	Score                int        `gorm:"column:score"`
	Rules                int        `gorm:"column:rules"`
	Strong               bool       `gorm:"column:strong"`
	Disposition          string     `gorm:"column:disposition"`
	PrimaryTrack         string     `gorm:"column:primary_track"`
	LeakScore            int        `gorm:"column:leak_score"`
	AbuseScore           int        `gorm:"column:abuse_score"`
	ResellScore          int        `gorm:"column:resell_score"`
	ManualReviewRequired bool       `gorm:"column:manual_review_required"`
	ArchiveOnlyNote      string     `gorm:"column:archive_only_note"`
	V2Evidence           string     `gorm:"column:v2_evidence;type:jsonb"`
	UpdatedAt            time.Time  `gorm:"column:updated_at"`
	Review               *string    `gorm:"column:review"`
	ReviewedAt           *time.Time `gorm:"column:reviewed_at"`
	ReviewedUntil        *time.Time `gorm:"column:reviewed_until"`
}

// TableName 固定表名。
func (Verdict) TableName() string { return "guard_verdicts" }

// CanaryBindingRow 是 guard_canary_bindings 的持久化行：唯一诱饵凭据、领走先验、状态推进与误伤回滚摘要。
type CanaryBindingRow struct {
	BindingID        string     `gorm:"column:binding_id;primaryKey"`
	WatchGroupID     *int64     `gorm:"column:watch_group_id"`
	SubscriptionID   uuid.UUID  `gorm:"column:subscription_id;type:uuid"`
	UserID           uuid.UUID  `gorm:"column:user_id;type:uuid"`
	ApprovedBy       string     `gorm:"column:approved_by"`
	ApprovedAt       time.Time  `gorm:"column:approved_at"`
	Epoch            int        `gorm:"column:epoch"`
	BaitIP           string     `gorm:"column:bait_ip"`
	BaitPort         int        `gorm:"column:bait_port"`
	BaitHost         string     `gorm:"column:bait_host"`
	BaitSNI          string     `gorm:"column:bait_sni"`
	Status           string     `gorm:"column:status"`
	AssignedAt       time.Time  `gorm:"column:assigned_at"`
	FirstDeliveredAt *time.Time `gorm:"column:first_delivered_at"`
	LastDeliveredAt  *time.Time `gorm:"column:last_delivered_at"`
	DeliveredPulls   int        `gorm:"column:delivered_pulls"`
	SelfCheckHits    int        `gorm:"column:self_check_hits"`
	HostileHits      int        `gorm:"column:hostile_hits"`
	LastHostileAt    *time.Time `gorm:"column:last_hostile_at"`
	DecidedAt        *time.Time `gorm:"column:decided_at"`
	DecisionReason   string     `gorm:"column:decision_reason"`
	Retired          bool       `gorm:"column:retired"`
	RollbackBy       string     `gorm:"column:rollback_by"`
	RollbackReason   string     `gorm:"column:rollback_reason"`
	RolledBackAt     *time.Time `gorm:"column:rolled_back_at"`
}

// TableName 固定表名。
func (CanaryBindingRow) TableName() string { return "guard_canary_bindings" }

// CoUseDisconnectRow 是 guard_co_use_disconnects 的一行：家庭合用超额短时断连租约。
type CoUseDisconnectRow struct {
	ID               uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	SubscriptionID   uuid.UUID  `gorm:"column:subscription_id;type:uuid"`
	UserID           uuid.UUID  `gorm:"column:user_id;type:uuid"`
	PeakDevices      int        `gorm:"column:peak_devices"`
	DeviceLimit      int        `gorm:"column:device_limit"`
	DisconnectedAt   time.Time  `gorm:"column:disconnected_at"`
	BlockedUntil     time.Time  `gorm:"column:blocked_until"`
	RestoredAt       *time.Time `gorm:"column:restored_at"`
	RestoreReason    string     `gorm:"column:restore_reason"`
	ThrottleApplied  bool       `gorm:"column:throttle_applied"`
	PrevThrottleKbps *int       `gorm:"column:prev_throttle_kbps"`
}

// TableName 固定表名。
func (CoUseDisconnectRow) TableName() string { return "guard_co_use_disconnects" }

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
