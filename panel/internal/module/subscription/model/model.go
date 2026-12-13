// Package model 是 subscription 模块的 GORM 结构体：只有字段和标签，表结构见迁移 00011_subscription.sql 与 00017_subscription_delivery.sql。
//
// jsonb 列（事件 payload）用 string 承载 JSON 文本，由 service 编解码。
// 库里生成或带默认值、写入时不该由 Go 给出的列（proxy_uuid、node_uid、remaining）标 `<-:false`。
package model

import (
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// Subscription 是 subscriptions 表的一行。
type Subscription struct {
	ID                 uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	UserID             uuid.UUID  `gorm:"column:user_id;type:uuid"`
	PlanID             uuid.UUID  `gorm:"column:plan_id;type:uuid"`
	PlanVersionID      uuid.UUID  `gorm:"column:plan_version_id;type:uuid"`
	PriceID            *uuid.UUID `gorm:"column:price_id;type:uuid"`
	Status             string     `gorm:"column:status"`
	CurrentPeriodStart time.Time  `gorm:"column:current_period_start"`
	CurrentPeriodEnd   time.Time  `gorm:"column:current_period_end"`
	// Permanent 为真是永久（期末落在远期哨兵，00139）：不再靠「期末晚于现在 50 年」猜
	Permanent             bool            `gorm:"column:permanent"`
	RenewalClosedAt       *time.Time      `gorm:"column:renewal_closed_at"`
	SnapshotAmount        decimal.Decimal `gorm:"column:snapshot_amount;type:numeric(20,2)"`
	SnapshotInterval      string          `gorm:"column:snapshot_interval"`
	SnapshotIntervalCount int             `gorm:"column:snapshot_interval_count"`
	DeviceLimit           *int            `gorm:"column:device_limit"`
	// 后台长期覆盖（00135）：流量主行每期上限（字节）或不限、限速（kbps，0 = 不限）；都空 = 跟随套餐版本
	TrafficLimitOverride     *int64     `gorm:"column:traffic_limit_override"`
	TrafficUnlimitedOverride bool       `gorm:"column:traffic_unlimited_override"`
	ThrottleKbpsOverride     *int       `gorm:"column:throttle_kbps_override"`
	Label                    *string    `gorm:"column:label"`
	ProxyUUID                uuid.UUID  `gorm:"column:proxy_uuid;type:uuid;<-:false"`
	NodeUID                  int64      `gorm:"column:node_uid;<-:false"`
	SourceOrderID            *uuid.UUID `gorm:"column:source_order_id;type:uuid"`
	// Reseller 为真是分销订阅（00148）：开在分销商名下转卖给他的客户，用户端「我的套餐」、零售下单、通知都不碰它
	Reseller bool `gorm:"column:reseller"`
	// ActivationPending 为真是待激活：客户第一次拉取才开始算周期，在此之前期末只是占位（CHECK 只许分销且 active）
	ActivationPending bool `gorm:"column:activation_pending"`
	// GiftCard 为真是分销礼品卡的那份（00231）：分销商原有的订阅入口一律当作不存在，只经 gift_card.go 的入口改
	GiftCard bool `gorm:"column:gift_card"`
	// 不活跃暂停（迁移 00222）：PausedAt/PausedBy 同空同非空，来源 system / reseller / admin；暂停只挡拉取，到期照走
	PausedAt *time.Time `gorm:"column:paused_at"`
	PausedBy *string    `gorm:"column:paused_by"`
	// InactivityExempt 豁免不活跃巡检（只能后台改）；InactivityFrom 是判定窗口起点（空 = 创建时刻）；InactivityWarnedAt 本轮已预告
	InactivityExempt   bool       `gorm:"column:inactivity_exempt"`
	InactivityFrom     *time.Time `gorm:"column:inactivity_from"`
	InactivityWarnedAt *time.Time `gorm:"column:inactivity_warned_at"`
	// AccountUserID 是分销订阅的挂靠账号（00213）：分销中心给每份建的普通账号，订阅仍归分销商；空 = 还没建
	AccountUserID *uuid.UUID `gorm:"column:account_user_id;type:uuid"`
	CreatedAt     time.Time  `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt     time.Time  `gorm:"column:updated_at;autoUpdateTime"`
}

// TableName 固定表名。
func (Subscription) TableName() string { return "subscriptions" }

// Event 是 subscription_events 表的一行（只追加）。
type Event struct {
	ID             uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	SubscriptionID uuid.UUID  `gorm:"column:subscription_id;type:uuid"`
	EventType      string     `gorm:"column:event_type"`
	FromStatus     *string    `gorm:"column:from_status"`
	ToStatus       string     `gorm:"column:to_status"`
	ActorKind      string     `gorm:"column:actor_kind"`
	ActorID        *uuid.UUID `gorm:"column:actor_id;type:uuid"`
	OrderID        *uuid.UUID `gorm:"column:order_id;type:uuid"`
	Payload        string     `gorm:"column:payload;type:jsonb"`
	OccurredAt     time.Time  `gorm:"column:occurred_at;autoCreateTime"`
}

// TableName 固定表名。
func (Event) TableName() string { return "subscription_events" }

// Credential 是 subscription_credentials 表的一行。
type Credential struct {
	ID             uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	SubscriptionID uuid.UUID  `gorm:"column:subscription_id;type:uuid"`
	UserID         uuid.UUID  `gorm:"column:user_id;type:uuid"`
	TokenHash      []byte     `gorm:"column:token_hash;type:bytea"`
	TokenPrefix    string     `gorm:"column:token_prefix"`
	TokenEncrypted []byte     `gorm:"column:token_encrypted;type:bytea"`
	Status         string     `gorm:"column:status"`
	RevokedAt      *time.Time `gorm:"column:revoked_at"`
	RevokedReason  *string    `gorm:"column:revoked_reason"`
	GraceUntil     *time.Time `gorm:"column:grace_until"`
	FetchCount     int64      `gorm:"column:fetch_count"`
	LastFetchedAt  *time.Time `gorm:"column:last_fetched_at"`
	RotatedCount   int        `gorm:"column:rotated_count"`
	RotatedAt      *time.Time `gorm:"column:rotated_at"`
	CreatedAt      time.Time  `gorm:"column:created_at;autoCreateTime"`
}

// TableName 固定表名。
func (Credential) TableName() string { return "subscription_credentials" }

// QuotaBalance 是 quota_balances 表的一行。LimitValue 为 nil 表示不限；Remaining 是库里的生成列（limit_value + bonus_value − consumed）。
type QuotaBalance struct {
	ID             uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	SubscriptionID uuid.UUID  `gorm:"column:subscription_id;type:uuid"`
	Metric         string     `gorm:"column:metric"`
	Period         string     `gorm:"column:period"`
	PeriodStart    time.Time  `gorm:"column:period_start"`
	PeriodEnd      *time.Time `gorm:"column:period_end"`
	LimitValue     *int64     `gorm:"column:limit_value"`
	// BonusValue 是本期额外送的量（礼品卡、后台加流量、盲盒奖品）：订阅套餐的周期行滚动时清零，一次性套餐的 total 行一直留着
	BonusValue int64     `gorm:"column:bonus_value"`
	Consumed   int64     `gorm:"column:consumed"`
	Remaining  *int64    `gorm:"column:remaining;<-:false"`
	CreatedAt  time.Time `gorm:"column:created_at;autoCreateTime"`
	UpdatedAt  time.Time `gorm:"column:updated_at;autoUpdateTime"`
}

// TableName 固定表名。
func (QuotaBalance) TableName() string { return "quota_balances" }

// ResetLog 是 traffic_reset_logs 表的一行（只追加）。
type ResetLog struct {
	ID             uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	SubscriptionID uuid.UUID  `gorm:"column:subscription_id;type:uuid"`
	UserID         uuid.UUID  `gorm:"column:user_id;type:uuid"`
	Metric         string     `gorm:"column:metric"`
	Reason         string     `gorm:"column:reason"`
	ConsumedBefore int64      `gorm:"column:consumed_before"`
	ConsumedAfter  int64      `gorm:"column:consumed_after"`
	ActorID        *uuid.UUID `gorm:"column:actor_id;type:uuid"`
	Note           *string    `gorm:"column:note"`
	CreatedAt      time.Time  `gorm:"column:created_at;autoCreateTime"`
}

// TableName 固定表名。
func (ResetLog) TableName() string { return "traffic_reset_logs" }

// FetchLog 是 subscription_fetch_log 表的一行（只追加）。未认证失败（not_found）的 CredentialID、SubscriptionID 为 nil。
type FetchLog struct {
	ID             uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	CredentialID   *uuid.UUID `gorm:"column:credential_id;type:uuid"`
	SubscriptionID *uuid.UUID `gorm:"column:subscription_id;type:uuid"`
	FetchedAt      time.Time  `gorm:"column:fetched_at;autoCreateTime"`
	RequestID      *string    `gorm:"column:request_id"`
	IPHash         []byte     `gorm:"column:ip_hash;type:bytea"`
	UAHash         []byte     `gorm:"column:ua_hash;type:bytea"`
	IPEnc          []byte     `gorm:"column:ip_enc;type:bytea"`
	UAEnc          []byte     `gorm:"column:ua_enc;type:bytea"`
	UAFamily       string     `gorm:"column:ua_family"`
	Result         string     `gorm:"column:result"`
	Format         *string    `gorm:"column:format"`
	NodeCount      int        `gorm:"column:node_count"`
	BytesSent      int        `gorm:"column:bytes_sent"`
	// Ops 为真是我们自己的运维拉取（带对了运维令牌，00130）：日志照记，统计与溯源不算
	Ops bool `gorm:"column:ops"`
}

// TableName 固定表名。
func (FetchLog) TableName() string { return "subscription_fetch_log" }
