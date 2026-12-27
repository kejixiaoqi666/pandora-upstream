package service

import (
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// addDays 返回零点 t（带站点时区）往后 n 天的零点；按日历加，夏令时那天也落在零点。
func addDays(t time.Time, n int) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d+n, 0, 0, 0, 0, t.Location())
}

// ---------------------------------------------------------------------------
// 概览（GET /overview）
// ---------------------------------------------------------------------------

// Overview 是看板概览。
type Overview struct {
	Users               UserCounts
	Subscriptions       SubscriptionCounts
	Nodes               NodeCounts
	Revenue             RevenueRow
	Orders              OrderCounts
	LedgerDriftAccounts int64
}

// UserCounts 是用户计数；Today 按站点时区的今天零点。
type UserCounts struct {
	Total, Active, Today, Last7Days int64
}

// SubscriptionCounts 是订阅计数；Active 即「生效」（subscription 的 StateLive 口径）。
type SubscriptionCounts struct {
	Active, Expiring7Days, Expired, New7Days int64
}

// NodeCounts 是节点计数。
type NodeCounts struct {
	Total, Online, OnlineUsers int64
}

// OrderCounts 是订单计数；「今天」按站点时区。
type OrderCounts struct {
	PaidToday, Pending, FailedToday int64
}

// RevenueRow 是全站收入。Actual* 是账本口径（平台收入科目净额），Adjustment* 是报表调整，
// 无前缀的是展示值 = 实际 + 调整。窗口都按站点时区：今天、昨天、近 7 天（含今天）、近 30 天（含今天）、全部。
type RevenueRow struct {
	Today, Yesterday, Last7Days, Last30Days, Total                       decimal.Decimal
	ActualToday, ActualYesterday, Actual7Days, Actual30Days, ActualTotal decimal.Decimal
	AdjustmentToday, Adjustment7Days, Adjustment30Days, AdjustmentTotal  decimal.Decimal
}

// ---------------------------------------------------------------------------
// 营收按日（GET /revenue/timeseries）
// ---------------------------------------------------------------------------

// RevenueSeries 是最近 Days 天（含今天，站点时区）按日补齐的营收，以及紧邻的前一个等长区间的展示净额合计。
type RevenueSeries struct {
	Days          int
	Points        []RevenuePoint
	PreviousTotal decimal.Decimal
}

// RevenuePoint 是一天的营收：DisplayedNet = ActualCredit − ActualDebit + Adjustment。
type RevenuePoint struct {
	Date         string // YYYY-MM-DD
	ActualCredit decimal.Decimal
	ActualDebit  decimal.Decimal
	Adjustment   decimal.Decimal
	DisplayedNet decimal.Decimal
}

// ---------------------------------------------------------------------------
// 报表调整（/revenue/adjustments）
// ---------------------------------------------------------------------------

// Adjustment 是一条报表调整或冲正。
type Adjustment struct {
	ID          uuid.UUID
	Amount      decimal.Decimal
	Reason      string
	EffectiveOn string // YYYY-MM-DD（站点时区的自然日）
	ReversalOf  *uuid.UUID
	CreatedBy   uuid.UUID
	// CreatedByEmail 是登记人邮箱；读不到时为 nil
	CreatedByEmail *string
	CreatedAt      time.Time
	// Reversed 表示这一条已被冲正
	Reversed bool
}

// CreateAdjustmentInput 是登记一条报表调整的输入；Amount 由 handler 从整数分换成元。
type CreateAdjustmentInput struct {
	Amount decimal.Decimal
	Reason string
	// EffectiveOn 为空表示站点时区的今天
	EffectiveOn string
}

// ---------------------------------------------------------------------------
// 流量统计（/dashboard/traffic/*）
// ---------------------------------------------------------------------------

// TrafficQuery 是流量统计的查询。Period 是 today / 7d / month / last_month / all / custom（空为 month），
// 只有 custom 用 From、To（站点时区的日期 YYYY-MM-DD，首尾都含）。NodeID 非空只看这一个节点（用户排行不收）。
type TrafficQuery struct {
	Period   string
	From, To string
	NodeID   *uuid.UUID
}

// TrafficRange 是实际统计的区间：From、To 是站点时区的日期，首尾都含。
// Since 是还留着数据的最早一天，没有数据为空；它晚于 From 时，From 到 Since 之间没有记录，不等于没有流量。
type TrafficRange struct {
	Period   string
	From, To string
	Since    string
}

// TrafficPoint 是一个时间桶；At 按 NodeTraffic.Unit 写成 2006-01-02T15、2006-01-02 或 2006-01。
type TrafficPoint struct {
	At               string
	Upload, Download int64
}

// NodeTrafficItem 是一个节点在区间内的流量。
type NodeTrafficItem struct {
	NodeID           uuid.UUID
	Name             string
	DisplayName      *string
	CountryCode      *string // 两位地区代码，没设为 nil
	Deleted          bool
	Upload, Download int64
}

// NodeTraffic 是节点流量统计：合计、连续的时间桶（没有流量的补 0）、按流量从大到小的全部节点。
type NodeTraffic struct {
	TrafficRange
	Unit             string // hour / day / month
	Upload, Download int64
	Points           []TrafficPoint
	Items            []NodeTrafficItem
}

// UserTrafficItem 是用户排行的一行；邮箱只给脱敏形式。
type UserTrafficItem struct {
	UserID            uuid.UUID
	EmailMasked       string
	Upload            int64
	Download          int64
	SubscriptionCount int64
}

// UserTraffic 是用户流量排行（前 userTrafficTop 名）；Upload、Download 是入账到订阅的合计，含没进榜的。
type UserTraffic struct {
	TrafficRange
	Upload, Download int64
	Items            []UserTrafficItem
}

// SiteTraffic 是网站排行（前 siteTrafficTop 个），数据来自访问留证，只有订阅数、没有字节。
// Users 按天去重后相加：一份订阅一天去过同一个网站算一次；外层的 Users 是每天有访问记录的订阅数之和。
type SiteTraffic struct {
	TrafficRange
	Enabled bool // 访问留证开关此刻开没开
	Users   int64
	Items   []SiteTrafficItem
}

// SiteTrafficItem 是一个网站（可注册域名）。
type SiteTrafficItem struct {
	Site  string
	Users int64
}

// ---------------------------------------------------------------------------
// 通知积压（/dashboard/backlog/notifications）
// ---------------------------------------------------------------------------

// BacklogThreshold 是积压判定：到期未发的最早一条等待超过它即 backlogged。
const BacklogThreshold = 600 * time.Second

// ScannerInterval 是 notify:dispatch 兜底扫描的间隔（展示用）。
const ScannerInterval = 30 * time.Second

// NotificationBacklog 是通知投递积压。State 为 clear / backlogged；Reason 为 no_due_backlog / within_threshold / lag_exceeded。
type NotificationBacklog struct {
	AsOf           time.Time
	State          string
	Ready          int64
	ReadyRetry     int64
	Scheduled      int64
	ScheduledRetry int64
	Failed         int64
	Suppressed     int64
	OldestReadyAt  *time.Time
	MaxReadyLag    int64 // 秒；Ready 为 0 时为 0
	LastSentAt     *time.Time
	Reason         string
}

// ---------------------------------------------------------------------------
// 需要处理（/dashboard/tasks）
// ---------------------------------------------------------------------------

// StaleOrderAfter 是「超时未支付」的门槛：下单这么久还挂着，说明过期任务没跑或卡住。
const StaleOrderAfter = 30 * time.Minute

// Tasks 是「需要处理」：后台不分权限，七项全部给。
type Tasks struct {
	AsOf                 time.Time
	TicketsOpen          TicketsOpenTask
	WithdrawalsPending   WithdrawalsPendingTask
	ResellerApplications ResellerApplicationsTask
	NodesOffline         NodesOfflineTask
	NodeCerts            NodeCertsTask
	OrdersPendingStale   OrdersPendingStaleTask
	NotificationsBacklog NotificationsBacklogTask
	Integrity            []IntegrityItem // 数据巡检各项最近一次的结果，按检查顺序；没跑过的不在里面
}

// TicketsOpenTask 是待客服处理的工单。
type TicketsOpenTask struct {
	Count             int64
	HighPriority      int64
	OldestWaitSeconds *int64
}

// WithdrawalsPendingTask 是待审核提现。
type WithdrawalsPendingTask struct {
	Count  int64
	Amount decimal.Decimal
}

// ResellerApplicationsTask 是待审核的分销申请。
type ResellerApplicationsTask struct {
	Count int64
}

// NodeRef 是失联节点样例。
type NodeRef struct {
	ID   uuid.UUID
	Name string
}

// NodesOfflineTask 是失联节点。
type NodesOfflineTask struct {
	Count                 int64
	Sample                []NodeRef
	LongestOfflineSeconds *int64
}

// NodeCertsTask 是证书要处理的节点（申请或续期失败、快到期或已过期）。
type NodeCertsTask struct {
	Count    int64
	Failing  int64
	Expiring int64
	Sample   []NodeRef
}

// OrdersPendingStaleTask 是超时未支付的订单。
type OrdersPendingStaleTask struct {
	Count            int64
	ThresholdSeconds int64
}

// NotificationsBacklogTask 是通知积压摘要。
type NotificationsBacklogTask struct {
	Queued       int64
	FailedTotal  int64
	BacklogState string
}

// ---------------------------------------------------------------------------
// 系统状态（/system/status）
// ---------------------------------------------------------------------------

// 组件状态。
const (
	StateOK      = "ok"
	StateWarn    = "warn"
	StateDown    = "down"
	StateUnknown = "unknown"
)

// SystemStatus 是系统状态页：备份、数据库、各组件，State 为 ok / degraded（任一组件 warn 或 down）。
type SystemStatus struct {
	Backup   BackupStatus
	Database *DatabaseStats // 读失败为 nil
	// DatabaseError 是 Database 为 nil 时给页面的一句话（不含内部错误细节）
	DatabaseError string
	State         string
	Components    []Component
	// Version、Commit 是回答这次请求的 serve 进程的版本号与构建提交（不进缓存：发版后立刻是新值），拿不到为空串
	Version, Commit string
}

// DatabaseStats 是数据库体积与连接数（三个数一起读到，或一个都没有）。
type DatabaseStats struct {
	SizeBytes      int64
	Connections    int64
	MaxConnections int64
}

// Component 是一个组件的探测结果。Key 是 postgres、redis、node_fabric、payment_callbacks、mail、telegram、sse、backup、disk、jobs、subscription_pull、tls_certs、node_access、geo_db 之一（顺序固定）。
// Metrics 的键与值由 handler 原样输出；LatencyMS 只在探测成功时有。
type Component struct {
	Key       string
	State     string
	LatencyMS *float64
	Metrics   map[string]any
	Message   string
}

// BackupFile 是一份加密备份（*.dump.age）。
type BackupFile struct {
	Name        string
	Size        int64
	ModTime     time.Time
	HasChecksum bool // 同名 .sha256 在不在
	HasSeal     bool // 同名 .seal 在不在
}

// BackupStatus 是备份目录的探测结果。Readable 为假时只有 Dir 与 Message；为真时 Message 为空，
// Latest / LatestAgeHours 只在有「有校验、有封条」的备份时有，MissingChecksum / MissingSeal 只在有备份文件时有。
type BackupStatus struct {
	Dir             string
	Readable        bool
	Message         string
	Count           int
	TotalBytes      int64
	Latest          *BackupFile
	LatestAgeHours  *int
	Stale           bool
	MissingChecksum *int
	MissingSeal     *int
	Recent          []BackupFile // 最新的至多 backupRecent 份
	// OffsiteConfigured 表示配了异地备份（WebDAV 配置文件在不在）；只在 Readable 时有意义。异地是可选的：没配是正常状态
	OffsiteConfigured bool
	// OffsiteLastOK 是最近一次异地上传成功的时间（备份脚本在备份目录里留的 .offsite-ok 的修改时间）；没有为 nil
	OffsiteLastOK *time.Time
	// OffsiteProblem 只在配了异地时有值：异地停了（几天没有上传）或连续几天没传成；空 = 没问题或没配
	OffsiteProblem string
	// SpaceShort：最近一次核心备份因空闲空间不足没有开始（备份脚本留的 .space-short 比最新一份还新），
	// 或全量因空间不足没做（.full-space-short 还在）；两样分开说，空 = 都没有
	SpaceShort string
	// SizeJump：最新一份比上一份突然大了三成以上；空 = 没有
	SizeJump string
}

// BackupProblem 是备份里单独进告警中心的一项（归在「数据库备份」这一行里，各自去重、各自收口）。
type BackupProblem struct {
	Key     string // 告警的组件代号
	Name    string
	Message string // 空 = 没问题
}

// Problems 列出备份的三项单独告警，Message 为空的是没问题（告警中心据此收口）；只在 Readable 时有意义。
func (b BackupStatus) Problems() []BackupProblem {
	return []BackupProblem{
		{"backup_offsite", "异地备份", b.OffsiteProblem},
		{"backup_space", "备份空间", b.SpaceShort},
		{"backup_size", "备份大小", b.SizeJump},
	}
}

// ---------------------------------------------------------------------------
// 行为趋势（GET /stats/timeseries）
// ---------------------------------------------------------------------------

// ActivityPoint 是行为趋势的一天。Day 形如 MM-DD（站点时区）。
type ActivityPoint struct {
	Day         string
	Registered  int64
	Logins      int64
	Orders      int64
	UniqueIPs   int64
	ActiveUsers int64
}
