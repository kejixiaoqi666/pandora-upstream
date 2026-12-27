// Package service 是 report 模块的业务层：后台看板（概览、营收按日、流量排行、通知积压、需要处理、系统状态、行为趋势）、
// 营收报表调整与冲正、行为趋势的按天汇总、数据巡检与告警（integrity.go）。
//
// report 只拥有三张表（revenue_report_adjustments、activity_daily、integrity_checks）；其余数字一律经属主模块 service 的
// 聚合读与只读检查（端口见下），不读别人的表。切日一律按站点时区（settings 的 site.timezone）。
//
// 营收口径：实际收入 = 平台收入科目（platform_revenue）全部分录的净额（贷 − 借）；
// 报表调整来自本模块的只追加表，只影响展示值（displayed = actual + adjustment），不回写账本。
package service

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	accesssvc "github.com/aegispanel/aegis/internal/module/access/service"
	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	commissionsvc "github.com/aegispanel/aegis/internal/module/commission/service"
	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/module/report/model"
	"github.com/aegispanel/aegis/internal/module/report/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	supportsvc "github.com/aegispanel/aegis/internal/module/support/service"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/integrity"
	"github.com/aegispanel/aegis/internal/pkg/tx"
	"github.com/redis/go-redis/v9"
)

// txRunner 是 *tx.Manager 的事务入口。
type txRunner interface {
	Do(ctx context.Context, fn func(ctx context.Context) error) error
}

// auditWriter 是 audit service 的写入面。
type auditWriter interface {
	Write(ctx context.Context, e auditsvc.Event) error
}

// store 是 service 对本模块 repo 的全部要求；*repo.Repo 实现它。
type store interface {
	// InsertAdjustment 插入一行调整或冲正（ID、CreatedAt 由库生成并回填）。
	InsertAdjustment(ctx context.Context, a *model.Adjustment) error
	// GetAdjustment 按 id 读一行；不存在回 false。
	GetAdjustment(ctx context.Context, id uuid.UUID) (model.Adjustment, bool, error)
	// LockAdjustment 取这一行的事务级咨询锁，串行化对同一行的冲正（只追加的表不能 FOR UPDATE）。
	LockAdjustment(ctx context.Context, id uuid.UUID) error
	// HasReversal 报告这一行是否已被冲正。
	HasReversal(ctx context.Context, id uuid.UUID) (bool, error)
	// ListAdjustments 按 created_at、id 倒序取至多 limit 行；Reversed 表示该行已被冲正。
	ListAdjustments(ctx context.Context, limit int) ([]repo.AdjustmentRow, error)
	// AdjustmentSumsByDay 按生效日汇总生效日在 [fromDay, toDay) 的调整金额（含冲正行）。
	AdjustmentSumsByDay(ctx context.Context, fromDay, toDay string) ([]repo.AdjustmentDayRow, error)
	// AdjustmentTotals 汇总全部调整金额（含冲正行）。
	AdjustmentTotals(ctx context.Context) (decimal.Decimal, error)
	// UpsertActivity 按 (tz, day) 覆盖写一批按天汇总。
	UpsertActivity(ctx context.Context, rows []model.ActivityDaily) error
	// ActivityRows 读 tz 下日子在 [fromDay, toDay) 的汇总行，按日子升序。
	ActivityRows(ctx context.Context, tz, fromDay, toDay string) ([]model.ActivityDaily, error)
	// PurgeActivity 删日子早于 beforeDay 的汇总行，一次至多 batch 行，返回删除行数。
	PurgeActivity(ctx context.Context, beforeDay string, batch int) (int, error)
	// LockIntegrityCheck 按代号读一项巡检结果并加行锁；还没有行回 false。
	LockIntegrityCheck(ctx context.Context, code string) (model.IntegrityCheck, bool, error)
	// SaveIntegrityCheck 按代号覆盖写一项巡检结果。
	SaveIntegrityCheck(ctx context.Context, c model.IntegrityCheck) error
	// SetIntegrityAck 确认（at 非空，确认到此刻的违例数与样例）或清掉确认（at 为空）。
	SetIntegrityAck(ctx context.Context, code string, at *time.Time) error
	// IntegrityChecks 读全部巡检结果。
	IntegrityChecks(ctx context.Context) ([]model.IntegrityCheck, error)
	// Ping 做一次 SELECT 1 往返。
	Ping(ctx context.Context) error
	// DatabaseStats 一条语句读库大小、当前连接数与连接上限。
	DatabaseStats(ctx context.Context) (repo.DatabaseStatsRow, error)
	// TableSizes 读每张表的总占用（系统目录），从大到小。
	TableSizes(ctx context.Context) ([]repo.TableSizeRow, error)
}

var _ store = (*repo.Repo)(nil)

// Settings 给站点时区与上线清单要看的几项配置；*settingssvc.Service 直接满足。
type Settings interface {
	Site(ctx context.Context) (settingssvc.Site, error)
	// 以下三项只给上线清单（setup.go）：邮件有没有配、Telegram 开没开、注册人机验证用哪家（空 = 没开）。
	MailConfigured(ctx context.Context) (bool, error)
	Telegram(ctx context.Context) (settingssvc.Telegram, error)
	SignupCaptchaProvider(ctx context.Context) (string, error)
}

// Users 是 identity 的聚合读；*identitysvc.Service 直接满足。
type Users interface {
	ReportUserCounts(ctx context.Context, since, recentSince time.Time) (identitysvc.ReportUserCounts, error)
	// Emails 批量取邮箱（调整列表的登记人、流量排行的脱敏邮箱）。
	Emails(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	// SignupWindows 给系统状态的业务指标：最近一段与前几天同一时段走完注册入口的次数（不含分销商挂靠、后台生成的账号）。
	SignupWindows(ctx context.Context, end time.Time, window time.Duration, days int) ([]int64, error)
	// SignupsWithSource、InviteVisitsByCode 给「按来源看」：一段时间里经用户端注册的账号与来源、邀请码按天的打开次数汇总。
	SignupsWithSource(ctx context.Context, from, to time.Time) ([]identitysvc.SignupWithSource, error)
	InviteVisitsByCode(ctx context.Context, fromDay, toDay string) (map[string]int64, error)
	// LastLogins 给续费批次「主人到过本面板」：用户最近一次登录。
	LastLogins(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]time.Time, error)
}

// Subscriptions 是 subscription 的聚合读；*subsvc.Service 直接满足。
type Subscriptions interface {
	ReportSubscriptionCounts(ctx context.Context, now, expiringBefore, createdSince time.Time) (subsvc.ReportSubscriptionCounts, error)
	OwnersBySubscription(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]uuid.UUID, error)
	ActiveUsersByDay(ctx context.Context, from, to time.Time) ([]subsvc.ActiveUsersDay, error)
	CheckExpireOverdue(ctx context.Context, now time.Time) (integrity.Result, error)
	CheckCloseOverdue(ctx context.Context, now time.Time) (integrity.Result, error)
	// LiveSubscriptionsByPlan 给巡检「有效订阅的线路里没有可服务节点」：按套餐数此刻有效的订阅（不含管理员）。
	LiveSubscriptionsByPlan(ctx context.Context, now time.Time) ([]subsvc.PlanLiveSubscriptions, error)
	// AdminDomainConfig 只给上线清单：订阅域名配了几个。
	AdminDomainConfig(ctx context.Context) (subsvc.DomainConfigView, error)
	// LatestFetchAt 给系统状态：订阅拉取日志最近一条的时间，没有为 nil。
	LatestFetchAt(ctx context.Context) (*time.Time, error)
	// FetchWindows 给系统状态的业务指标：最近一段与前几天同一时段成功的订阅拉取次数。
	FetchWindows(ctx context.Context, end time.Time, window time.Duration, days int) ([]int64, error)
	// ExpiringLive 给销售看板的到期前瞻：周期在 (now, until] 内结束的生效订阅。
	ExpiringLive(ctx context.Context, now, until time.Time) ([]subsvc.ExpiringSubscription, error)
	// RenewalPeriods 给续费批次：到期的订阅期。
	RenewalPeriods(ctx context.Context, from, to time.Time) ([]subsvc.RenewalPeriod, error)
}

// Nodes 是 node 的聚合读；*nodesvc.Service 直接满足。
type Nodes interface {
	ServerDiagnostics(ctx context.Context, now time.Time) (nodesvc.ServerDiagnostics, error)
	CheckRetiredRuntime(ctx context.Context) (integrity.Result, error)
	// CheckLongOfflineServers 给巡检「服务器长时间离线」：在用的服务器超过门槛没心跳。
	CheckLongOfflineServers(ctx context.Context, now time.Time) (integrity.Result, error)
	// CheckZeroTrafficNodes 给巡检「在役节点长时间零流量」：能下发、服务器在线、建满门槛，门槛内却一个字节都没有。
	CheckZeroTrafficNodes(ctx context.Context, now time.Time) (integrity.Result, error)
	ReportNodeCounts(ctx context.Context, now time.Time) (nodesvc.ReportNodeCounts, error)
	OfflineNodes(ctx context.Context, now time.Time, sample int) (nodesvc.OfflineNodes, error)
	CertAttentionNodes(ctx context.Context, now time.Time, sample int) (nodesvc.CertAttention, error)
	ConfigLaggingCount(ctx context.Context) (int64, error)
	// ServingNodeCounts 给同一项巡检：每个套餐绑定线路里可服务的节点数（与套餐列表同口径）。
	ServingNodeCounts(ctx context.Context, planIDs []uuid.UUID) (map[uuid.UUID]int64, error)
	// NodeLabels 给流量统计补节点名，含已删除的节点。
	NodeLabels(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]nodesvc.NodeLabel, error)
}

// Usage 是 usage 的流量聚合读（节点上报的流量属 usage）；*usagesvc.Service 直接满足。
type Usage interface {
	TrafficBySubscription(ctx context.Context, from, to time.Time) ([]usagesvc.SubscriptionTraffic, error)
	NodeTrafficBuckets(ctx context.Context, from, to time.Time, unit, tz string, nodeID *uuid.UUID) ([]usagesvc.NodeTrafficBucket, error)
	OldestNodeTraffic(ctx context.Context, nodeID *uuid.UUID) (time.Time, bool, error)
	OldestUserTraffic(ctx context.Context) (time.Time, bool, error)
}

// Sites 是 access 的网站汇总读（访问留证按天汇总，不带账号）；*accesssvc.Service 直接满足。
type Sites interface {
	Enabled(ctx context.Context) (bool, error)
	OldestSiteDay(ctx context.Context) (string, error)
	TopSites(ctx context.Context, from, to string, limit int) (accesssvc.SiteVisits, error)
}

// Ledger 是 ledger 的聚合读；*ledgersvc.Service 直接满足。
type Ledger interface {
	RevenueByDay(ctx context.Context, from, to time.Time) ([]ledgersvc.RevenueDay, error)
	RevenueTotals(ctx context.Context) (ledgersvc.RevenueTotal, error)
	CheckDrift(ctx context.Context) (integrity.Result, error)
	CheckHolds(ctx context.Context) (integrity.Result, error)
}

// Orders 是 order 的聚合读；*ordersvc.Service 直接满足。
type Orders interface {
	ReportOrderCounts(ctx context.Context, since, staleBefore time.Time) (ordersvc.ReportOrderCounts, error)
	PendingStaleCount(ctx context.Context, staleBefore time.Time) (int64, error)
	CheckPaidUnfulfilled(ctx context.Context) (integrity.Result, error)
	CheckReservations(ctx context.Context) (integrity.Result, error)
	UnsettledAmong(ctx context.Context, ids []uuid.UUID) ([]uuid.UUID, error)
	// SalesBreakdown 与 LastPaidAmounts 给销售看板：窗口内套餐销售的拆分、订阅最近一笔付费。
	SalesBreakdown(ctx context.Context, from, to time.Time) (ordersvc.SalesBreakdown, error)
	LastPaidAmounts(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error)
	// LegacyLastPaidByUser 是迁入的旧订单里每个用户最近一笔新购或续费的总额：订阅在面板里没有付费订单时用它估续费额。
	LegacyLastPaidByUser(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error)
	// TopupTotals 给每日日报：窗口内余额充值的实付与单数。
	TopupTotals(ctx context.Context, from, to time.Time) (ordersvc.KindSales, error)
	// SignupPaidByUsers 给「按来源看」：新注册账号注册后的第一笔付费与 30 天内的实付。
	SignupPaidByUsers(ctx context.Context, signupAt map[uuid.UUID]time.Time) (map[uuid.UUID]ordersvc.SignupPaid, error)
	// FulfilledNewOrderTimes 给续费批次「同一个人新买了一份」。
	FulfilledNewOrderTimes(ctx context.Context, ids []uuid.UUID, from, to time.Time) (map[uuid.UUID][]time.Time, error)
}

// Payments 是 payment 的聚合读；*paymentsvc.Service 直接满足。
type Payments interface {
	StuckCallbackCount(ctx context.Context, receivedBefore time.Time) (int64, error)
	// OnlinePaymentRhythm 与 PingAcceptingProviders 给系统状态：在线收款的节奏、收新单渠道的定时连通测试。
	OnlinePaymentRhythm(ctx context.Context, since, until time.Time) (paymentsvc.PaymentRhythm, error)
	PingAcceptingProviders(ctx context.Context) ([]paymentsvc.ProviderPing, error)
	SettledPaymentsSince(ctx context.Context, since time.Time) ([]integrity.OrderRef, error)
	// ListProviders 只给上线清单：有没有能收新订单的支付渠道。
	ListProviders(ctx context.Context) ([]paymentsvc.ProviderView, error)
}

// Plans 是 catalog 的只读读取：上线清单看有没有在售套餐、数据巡检查套餐名与额度；*catalogsvc.Service 直接满足。
type Plans interface {
	ListPlans(ctx context.Context, f catalogsvc.PlanFilter) ([]catalogsvc.PlanSummary, error)
	// CheckPlanNameTraffic 给巡检「套餐名里的流量与额度不符」。
	CheckPlanNameTraffic(ctx context.Context) (integrity.Result, error)
}

// Commissions 是 commission 的聚合读；*commissionsvc.Service 直接满足。
type Commissions interface {
	PendingWithdrawalSums(ctx context.Context) (commissionsvc.PendingWithdrawalSum, error)
	EntriesSince(ctx context.Context, since time.Time) ([]integrity.OrderRef, error)
}

// Resellers 是 reseller 的聚合读：待审分销申请数；*resellersvc.Service 直接满足。
type Resellers interface {
	PendingApplicationCount(ctx context.Context) (int64, error)
}

// Giftcards 是 giftcard 的只读检查；*giftcardsvc.Service 直接满足。
type Giftcards interface {
	CheckRedemptions(ctx context.Context) (integrity.Result, error)
}

// Tickets 是 support 的聚合读；*supportsvc.Service 直接满足。
type Tickets interface {
	OpenTicketStats(ctx context.Context, now time.Time) (supportsvc.OpenTicketStats, error)
	TicketsCreated(ctx context.Context, from, to time.Time) (int64, error)
}

// Notices 是 notify 的聚合读与管理员群组巡检告警；*notifysvc.Service 直接满足。
type Notices interface {
	DeliveryBacklog(ctx context.Context, now time.Time) (notifysvc.DeliveryBacklog, error)
	DeliveryCountsByChannel(ctx context.Context, now time.Time) (map[string]notifysvc.ChannelDeliveryCounts, error)
	NotifyAdminsIntegrity(ctx context.Context, in notifysvc.IntegrityAlert) (bool, error)
	AdminDailyReportEnabled(ctx context.Context) (bool, error)
	NotifyAdminsDaily(ctx context.Context, r notifysvc.DailyReport) (bool, error)
	RaiseSystemAlert(ctx context.Context, in notifysvc.SystemAlert) error
	ResolveSystemAlerts(ctx context.Context, components []string) (int, error)
}

// Activity 是 audit 的按天行为统计；*auditsvc.Service 直接满足。
type Activity interface {
	ActivityByDay(ctx context.Context, from, to time.Time, a auditsvc.ActivityActions) ([]auditsvc.ActivityDay, error)
}

// Pinger 探测 Redis 是否可达（系统状态页的 redis 组件），由 app 装配适配器实现。
type Pinger interface {
	Ping(ctx context.Context) error
}

// RedisFallbacks 报告本进程因 Redis 不可用而降级的累计次数与最近一次时间（系统状态页 redis、sse 两项），由 app 装配限流器与实时发布器。
type RedisFallbacks interface {
	RateLimitFallbacks() (int64, time.Time)
	PublishFailures() (int64, time.Time)
}

// StreamCounter 报告本机 SSE 连接数与广播订阅是否正常（系统状态页的 sse 组件），由 app 装配 Hub 实现。
type StreamCounter interface {
	Count() int
	Live() bool
}

// Deps 是 report 依赖的各属主模块端口，app 装配时一次给全；缺哪个 MissingPorts 报哪个。
type Deps struct {
	Settings      Settings
	Users         Users
	Subscriptions Subscriptions
	Nodes         Nodes
	Usage         Usage
	Sites         Sites
	Ledger        Ledger
	Orders        Orders
	Payments      Payments
	Plans         Plans
	Commissions   Commissions
	Resellers     Resellers
	Giftcards     Giftcards
	Tickets       Tickets
	Notices       Notices
	Activity      Activity
	Redis         Pinger
	// Domains 给系统状态的证书探测：对外域名清单；可为 nil（该项显示状态未知）
	Domains PanelDomains
	// Access 给系统状态的节点访问留证一项：久未上报、记不全的服务器名；可为 nil（该项显示状态未知）
	Access AccessHealth
	// GeoDBs 给系统状态的 IP 库日期一项：已加载的库与库日期；可为 nil（该项显示状态未知）
	GeoDBs GeoDBVersions
	// Queues 给系统状态的任务队列一项：asynq 各队列积压与失败；可为 nil（该项显示状态未知）
	Queues TaskQueues
	// Fallbacks 给系统状态的 redis、sse 两项：限流降级放行、实时推送没发出的计数；可为 nil（不显示降级）
	Fallbacks RedisFallbacks
}

// Options 是 report 的可配项。
type Options struct {
	// BackupDir 是加密备份所在目录（config 的 backup.dir）；为空表示没配置
	BackupDir string
}

// Service 是 report 模块对外的唯一入口。
type Service struct {
	repo        store
	tx          txRunner
	audit       auditWriter
	deps        Deps
	opt         Options
	now         func() time.Time
	rdb         *redis.Client
	streams     StreamCounter
	diagnostics RuntimeDiagnostics
	certs       certCache
	pings       paymentPings
}

// New 构造 report service。
func New(r *repo.Repo, txm *tx.Manager, audit *auditsvc.Service, deps Deps, opt Options) *Service {
	return newService(r, txm, audit, deps, opt)
}

// newService 是 New 的接口版本，单测用假实现。
func newService(r store, txm txRunner, audit auditWriter, deps Deps, opt Options) *Service {
	return &Service{
		repo:  r,
		tx:    txm,
		audit: audit,
		deps:  deps,
		opt:   opt,
		now:   func() time.Time { return time.Now().UTC().Truncate(time.Microsecond) },
	}
}

// MissingPorts 返回没装配的必需端口名（装配完成后由 internal/app 统一检查）。
// 不算必需：diagnostics（只在 serve 注入运行指标）与 streams（只在 serve 注入 SSE Hub）。
func (s *Service) MissingPorts() []string {
	d := s.deps
	var out []string
	for _, p := range []struct {
		name string
		ok   bool
	}{
		{"Settings", d.Settings != nil},
		{"Users", d.Users != nil},
		{"Subscriptions", d.Subscriptions != nil},
		{"Nodes", d.Nodes != nil},
		{"Usage", d.Usage != nil},
		{"Sites", d.Sites != nil},
		{"Ledger", d.Ledger != nil},
		{"Orders", d.Orders != nil},
		{"Payments", d.Payments != nil},
		{"Plans", d.Plans != nil},
		{"Commissions", d.Commissions != nil},
		{"Resellers", d.Resellers != nil},
		{"Giftcards", d.Giftcards != nil},
		{"Tickets", d.Tickets != nil},
		{"Notices", d.Notices != nil},
		{"Activity", d.Activity != nil},
		{"Redis", d.Redis != nil},
		{"Cache", s.rdb != nil},
	} {
		if !p.ok {
			out = append(out, p.name)
		}
	}
	return out
}

// location 读站点时区；时区名解析失败（tzdata 缺失、设置被手改坏）回 500，不悄悄退回 UTC 把钱算到错的日子里。
func (s *Service) location(ctx context.Context) (*time.Location, error) {
	site, err := s.deps.Settings.Site(ctx)
	if err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(site.Timezone)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, fmt.Errorf("站点时区 %q 无法解析: %w", site.Timezone, err))
	}
	return loc, nil
}

// midnight 返回 t 在 loc 里那一天的零点（带 loc）。
func midnight(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

// dayString 把站点时区的零点格式化成 YYYY-MM-DD。
func dayString(t time.Time) string { return t.Format(time.DateOnly) }
