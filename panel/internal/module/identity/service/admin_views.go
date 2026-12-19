package service

import (
	"context"
	"time"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// 本文件由块负责人定稿：后台用户列表、用户详情、用户组列表要的跨模块数据（视图类型与端口）。
// 实现方：subscription（OpsSubscriptions.AdminSubs，subscription/service/admin_reads.go）、
// app 适配器（OpsOrders.RecentOrders、OpsWallets、OpsGroupUsage，app/adapters.go）、notify（OpsTelegram）。
// 改这里要同时改实现方。

// ---- 订阅 ----

// AdminQuota 是一行配额（与用户端「我的套餐」同口径）；Limit 为 nil 表示不限，Remaining 同理。
type AdminQuota struct {
	Metric string
	// Period 配额周期 total / cycle / day / month；后台改上限要按指标 + 周期定位一行
	Period    string
	Limit     *int64
	Consumed  int64
	Remaining *int64
}

// AdminSub 是后台看到的一份订阅。
type AdminSub struct {
	ID uuid.UUID
	// PlanID 是这一份现在的套餐（后台换套餐选目标时排除它、按它的类型筛候选）
	PlanID      uuid.UUID
	Label       *string
	PlanName    string
	PlanVersion int
	// Status 是库里的 status（active / expired）
	Status string
	// Live 是此刻是否生效（subscription 的状态口径 live）
	Live        bool
	PeriodStart time.Time
	PeriodEnd   time.Time
	// Permanent 是订阅上的永久标记（subscription 的 `permanent` 列）：期末是远期哨兵，后台不写天数
	Permanent bool
	// Amount 是订阅上的价格快照
	Amount decimal.Decimal
	// Quotas 按 metric 升序、同一指标内周期起点倒序；永不为 nil
	Quotas []AdminQuota
	// DeviceLimitOverride 是管理员覆盖（nil 沿用套餐版本，0 不限）；PlanMaxDevices 是锁定版本的设备数（nil 不限）
	DeviceLimitOverride *int
	PlanMaxDevices      *int
	// TrafficOverride 是每期流量的长期覆盖方式：plan（跟随套餐）/ limit / unlimited；TrafficOverrideBytes 只在 limit 时有值。
	// PlanTrafficBytes 是锁定版本的每期流量（nil 不限）。ThrottleOverrideKbps 是限速覆盖（nil 跟随套餐，0 不限），PlanThrottleKbps 是版本限速（nil 不限）
	TrafficOverride      string
	TrafficOverrideBytes *int64
	PlanTrafficBytes     *int64
	ThrottleOverrideKbps *int
	PlanThrottleKbps     *int
	// OnlineDevices 是在线设备数（计数口读失败时按 0）
	OnlineDevices int
	// IsTrial 是注册试用发的那一份（subscription_trials 里有它；续过费仍算）
	IsTrial bool
	// PausedAt、PausedBy 是订阅链接暂停（不活跃巡检 system、分销商 reseller、后台 admin），没暂停为 nil；InactivityExempt 是不活跃豁免
	PausedAt         *time.Time
	PausedBy         *string
	InactivityExempt bool
}

// AdminUserSubs 是一个用户的全部订阅。
type AdminUserSubs struct {
	// Subscriptions 按创建时间倒序；永不为 nil
	Subscriptions []AdminSub
	// Current 是「当前订阅」（生效的优先，再到期晚的，再创建晚的），是 Subscriptions 里那一项的副本；没有订阅为 nil
	Current *AdminSub
}

// ---- 订单 ----

// AdminOrderRow 是后台订单列表的一行（与 GET v1/orders 同口径，金额是 decimal，handler 转分）。
type AdminOrderRow struct {
	ID             uuid.UUID
	OrderNo        string
	UserEmail      string
	Kind           string
	Status         string
	Total          decimal.Decimal
	Payable        decimal.Decimal
	Paid           decimal.Decimal
	BalanceApplied decimal.Decimal
	CreatedAt      time.Time
	PaidAt         *time.Time
	ProviderCode   *string
	ProviderName   *string
	// Method 是成功那笔收款的支付方式；没有收款为 nil
	Method *string
	// PlanName 是首项为套餐时的快照名，否则空串；Interval、IntervalCount 是首项的周期，没有为空串、0
	PlanName      string
	Interval      string
	IntervalCount int
	ItemCount     int
	Manual        bool
	// Source、SourceDetail 是订单的下单来源与明细（同 order 后台列表的 source、source_detail）
	Source       string
	SourceDetail string
}

// ---- Telegram ----

// TelegramRef 是用户的 Telegram 绑定。
type TelegramRef struct {
	Username string
	BoundAt  time.Time
}

// ---- 用户组引用 ----

// PoolRef 是一个权限组的 id 与名称。
type PoolRef struct {
	ID   uuid.UUID
	Name string
}

// GroupUsage 是一个用户组被别处引用的情况。
type GroupUsage struct {
	// Plans 是把该组列入可见名单的草稿与在售套餐数（归档套餐不算，删组时一并释放）
	Plans int64
	// Coupons 是限定该组的优惠券数（不分状态）
	Coupons int64
	// ExclusivePools 是把该组列入「仅限用户组」名单的权限组，按名称、id 升序
	ExclusivePools []PoolRef
}

// ---- 端口 ----

// OpsWallets 由 app 适配器包 ledger 实现。
type OpsWallets interface {
	// UserBalances 返回这批用户的可用余额（每个入参都有值，没有科目的为 0）。
	UserBalances(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error)
	// HeldBalances 返回这批用户被待付订单冻结的余额（每个入参都有值，没有的为 0）；彻底删除时取消待付单会把它放回余额。
	HeldBalances(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]decimal.Decimal, error)
	// UserIDsByBalance 按余额闭区间圈人（lo、hi 哪端为 nil 就不限那端）：exclude 为 false 时只保留 ids 里的用户，
	// 为 true 时排除 ids 里的用户（没有科目的用户余额按 0 算，所以区间含 0 时给的是排除名单）。
	UserIDsByBalance(ctx context.Context, lo, hi *decimal.Decimal) (ids []uuid.UUID, exclude bool, err error)
}

// OpsTelegram 由 notify 实现。
type OpsTelegram interface {
	// AdminTelegramBinding 返回用户的 Telegram 绑定；没绑定为 nil。
	AdminTelegramBinding(ctx context.Context, userID uuid.UUID) (*TelegramRef, error)
}

// OpsGroupUsage 由 app 适配器组合 catalog、promo、node 实现。
type OpsGroupUsage interface {
	// GroupUsage 返回各用户组被引用的情况；没有任何引用的组不在结果里。
	GroupUsage(ctx context.Context) (map[uuid.UUID]GroupUsage, error)
}

// UseOpsWallets 只在启动装配时调用（不并发安全）。
func (s *Service) UseOpsWallets(w OpsWallets) { s.wallets = w }

// UseOpsTelegram 只在启动装配时调用（不并发安全）。
func (s *Service) UseOpsTelegram(t OpsTelegram) { s.telegram = t }

// OpsDefense 由 app 适配器转给 node 的防御视图（按 IP 查，只读）。
// 没装配时用户详情里不带防御视图，别的功能照常。
type OpsDefense interface {
	UserDefense(ctx context.Context, ips []string) (DefenseView, error)
}

// UseOpsDefense 只在启动装配时调用（不并发安全）。
func (s *Service) UseOpsDefense(d OpsDefense) { s.defense = d }

// UseOpsGroupUsage 只在启动装配时调用（不并发安全）。
func (s *Service) UseOpsGroupUsage(g OpsGroupUsage) { s.groupUsage = g }

func (s *Service) needWallets() (OpsWallets, error) {
	if s.wallets == nil {
		return nil, errs.Wrap(errs.Unavailable, errNotWired)
	}
	return s.wallets, nil
}

func (s *Service) needTelegram() (OpsTelegram, error) {
	if s.telegram == nil {
		return nil, errs.Wrap(errs.Unavailable, errNotWired)
	}
	return s.telegram, nil
}

func (s *Service) needGroupUsage() (OpsGroupUsage, error) {
	if s.groupUsage == nil {
		return nil, errs.Wrap(errs.Unavailable, errNotWired)
	}
	return s.groupUsage, nil
}
