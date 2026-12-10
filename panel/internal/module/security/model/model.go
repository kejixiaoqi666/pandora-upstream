// Package model 是 security 模块（原 guard）的 GORM 结构体，只有字段与标签。
package model

import (
	"time"

	"github.com/google/uuid"
)

// Rule 是 guard_rules 的一行。
type Rule struct {
	ID        uuid.UUID  `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	Kind      string     `gorm:"column:kind"`
	Action    string     `gorm:"column:action"`
	Scope     string     `gorm:"column:scope"`
	Value     string     `gorm:"column:value"`
	Note      string     `gorm:"column:note"`
	CreatedBy *uuid.UUID `gorm:"column:created_by;type:uuid"`
	CreatedAt time.Time  `gorm:"column:created_at;autoCreateTime"`
	// ExpiresAt 为空是永久；Source 是 manual（后台手加）或 auto（自动临时封禁）
	ExpiresAt *time.Time `gorm:"column:expires_at"`
	Source    string     `gorm:"column:source;default:manual"`
}

// TableName 固定表名。
func (Rule) TableName() string { return "guard_rules" }

// Settings 是 guard_settings 的唯一一行（ID 恒为 1）。
type Settings struct {
	ID                     int16      `gorm:"column:id;primaryKey"`
	Mode                   string     `gorm:"column:mode"`
	SubIPPerMinute         int        `gorm:"column:sub_ip_per_minute"`
	BlockDatacenter        bool       `gorm:"column:block_datacenter"`
	BlockScanner           bool       `gorm:"column:block_scanner"`
	ScoreObserve           int        `gorm:"column:score_observe"`
	ScoreHoneypot          int        `gorm:"column:score_honeypot"`
	ScoreBlock             int        `gorm:"column:score_block"`
	SiteIPPerMinute        int        `gorm:"column:site_ip_per_minute"`
	SiteBlockDatacenter    bool       `gorm:"column:site_block_datacenter"`
	SiteBlockScanner       bool       `gorm:"column:site_block_scanner"`
	SiteChallenge          bool       `gorm:"column:site_challenge"`
	SiteRequireIPv4        bool       `gorm:"column:site_require_ipv4"`
	SubEnumLimit           int        `gorm:"column:sub_enum_limit"`
	SubWatermark           bool       `gorm:"column:sub_watermark"`
	InsiderGroupSNI        bool       `gorm:"column:insider_group_sni"`
	AlertHitsPerHour       int        `gorm:"column:alert_hits_per_hour"`
	AlertLeakIPs           int        `gorm:"column:alert_leak_ips"`
	SubDailyPullLimit      int        `gorm:"column:sub_daily_pull_limit"`
	AutoBan                bool       `gorm:"column:auto_ban"`
	AutoBanHits            int        `gorm:"column:auto_ban_hits"`
	AutoBanMinutes         int        `gorm:"column:auto_ban_minutes"`
	BlockReport            bool       `gorm:"column:block_report"`
	CouseDisconnect        bool       `gorm:"column:couse_disconnect"`
	CouseDisconnectMinutes int        `gorm:"column:couse_disconnect_minutes"`
	UpdatedBy              *uuid.UUID `gorm:"column:updated_by;type:uuid"`
	UpdatedAt              time.Time  `gorm:"column:updated_at;autoUpdateTime"`
}

// TableName 固定表名。
func (Settings) TableName() string { return "guard_settings" }

// Event 是 guard_events 的一行（只有被拦与本应被拦的请求）。
type Event struct {
	ID        uuid.UUID `gorm:"column:id;type:uuid;primaryKey;default:uuidv7()"`
	RequestID *string   `gorm:"column:request_id"`
	At        time.Time `gorm:"column:at"`
	Scope     string    `gorm:"column:scope"`
	Verdict   string    `gorm:"column:verdict"`
	Reason    string    `gorm:"column:reason"`
	IP        string    `gorm:"column:ip"`
	UserAgent string    `gorm:"column:user_agent"`
	TokenHash string    `gorm:"column:token_hash"`
	Detail    string    `gorm:"column:detail"`
}

// TableName 固定表名。
func (Event) TableName() string { return "guard_events" }

// Hourly 是 guard_hourly 的一行。
type Hourly struct {
	Hour    time.Time `gorm:"column:hour;primaryKey"`
	Scope   string    `gorm:"column:scope;primaryKey"`
	Verdict string    `gorm:"column:verdict;primaryKey"`
	Reason  string    `gorm:"column:reason;primaryKey"`
	N       int64     `gorm:"column:n"`
}

// TableName 固定表名。
func (Hourly) TableName() string { return "guard_hourly" }
