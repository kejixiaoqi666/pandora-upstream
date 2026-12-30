package service

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 订单种类（库里 CHECK 同一集合）。KindUpgrade 是换套餐（升级与降级、跨类型「换掉」都用它，方向由金额决定）。
const (
	KindNew     = "new"
	KindRenewal = "renewal"
	KindTopup   = "topup"
	KindUpgrade = "upgrade"
	// KindStack 是一次性套餐再买同一个、选「叠加到这一份」：总流量加上、天数顺延（subscription.Stack）
	KindStack = "stack"
	// KindTrafficReset 是用户自己买的「流量重置」：付款后把目标订阅当期已用流量清零（xb-order #32）
	KindTrafficReset = "traffic_reset"
	// KindBoost 是用户买的「流量加油包」：付款后把订单行快照的流量加到目标订阅本期可用流量上，本期结束作废
	KindBoost = "boost"
	// KindNode 是独立节点购买（V-84 二期）：付款后把节点授权给买家，加进他自己的订阅线路；不挂订阅、不用优惠券
	KindNode = "node"
)

// 订单状态：库里只写这五种。StatusPaid 只在结算事务内短暂出现（随后同一事务转 fulfilled）。
const (
	StatusPending   = "pending_payment"
	StatusPaid      = "paid"
	StatusFulfilled = "fulfilled"
	StatusCancelled = "cancelled"
	StatusExpired   = "expired"
)

// FilterStatuses 是列表筛选接受的状态（前端 ORDER_STATUSES 全集，即库里的 5 态）；不在这里的回 400。
var FilterStatuses = []string{
	StatusPending, StatusPaid, StatusFulfilled, StatusCancelled, StatusExpired,
}

// FilterKinds 是后台列表按类型筛选接受的订单种类（库里的 7 种）。
var FilterKinds = []string{KindNew, KindRenewal, KindUpgrade, KindStack, KindTopup, KindTrafficReset, KindNode, KindBoost}

// FilterSources 是后台列表按下单来源筛选接受的值（历史单的空来源不单独筛）。
var FilterSources = []string{SourceWeb, SourceClient, SourceAPI, SourceAdmin, SourceReseller}

// 订单列表的排序键：缺省按创建时间，也可按订单总额。
const (
	SortCreated = "created"
	SortAmount  = "amount"
)

// 预留状态。
const (
	ReservationHeld     = "held"
	ReservationCaptured = "captured"
	ReservationReleased = "released"
)

// 预留流水的事件种类。释放只有超时（expire）与取消（cancel）两条路。
const (
	EventReserve = "reserve"
	EventCapture = "capture"
	EventExpire  = "expire"
	EventCancel  = "cancel"
)

// 预留流水上的操作者种类。
const (
	ActorUser    = "user"
	ActorAdmin   = "admin"
	ActorSystem  = "system"
	ActorPayment = "payment"
)

// 取消、超时的原因：都写进预留的 release_reason；只有取消写订单的 cancel_reason（超时不写）。
const (
	ReasonUserCancelled  = "user_cancelled"
	ReasonExpired        = "expired"
	ReasonAccountDeleted = "account_deleted" // 后台注销账号时一并取消（CancelUserPending）
	ReasonAdminCancelled = "admin_cancelled" // 后台取消、没填原因（原因选填，用户 2026-11-10 定）
	ReasonPlanArchived   = "plan_archived"   // 套餐归档后才到账：不开通，钱转余额，订单关掉（CloseArchivedOrder）
	// ReasonPaymentRefunded 是渠道的退款通知先于付款成功到达：不开通，钱进挂账或当场按原路退款收口，订单关掉（CloseRefundedOrder）
	ReasonPaymentRefunded = "payment_refunded"
)

// 审计动作名与资源类型。
const (
	ActionOrderCreated      = "order.created"
	ActionRenewalCreated    = "subscription.renewal_created"
	ActionTopupCreated      = "balance.topup_created"
	ActionOrderCancelled    = "order.cancelled"
	ActionOrderExpired      = "order.expired"
	ActionOrderMarkedPaid   = "order.marked_paid"
	ActionPaymentSucceeded  = "payment.succeeded"
	ActionPlanChangeCreated = "subscription.plan_change_created"
	ActionManualCreated     = "order.manual_created"
	ResourceOrder           = "order"
)

// 时间与金额口径。
const (
	// PaymentWindow 是建单到付款期限的时长。
	PaymentWindow = 30 * time.Minute
	// QuoteAsOfWindow 是确认下单时带回的报价时刻最多早于现在多久。
	QuoteAsOfWindow = 10 * time.Minute
	// MaxSmallDueCents 是换套餐零头一次最多免掉的钱（分）；只有用户端换套餐能免。
	MaxSmallDueCents = 99
	// TopupMinCents、TopupMaxCents 是单笔充值的上下限（分）。
	TopupMinCents = 100
	TopupMaxCents = 5_000_000
	// ExpireBatchDefault、ExpireBatchMax 是超时释放一轮处理的订单数。
	ExpireBatchDefault = 50
	ExpireBatchMax     = 500
	// maxQuoteRows 是换套餐报价最多展开的订阅数与目标套餐数。
	maxQuoteRows = 20
	// referenceMaxRunes 是线下凭证号的最大字数。
	referenceMaxRunes = 128
)

// 对外的固定错误。同一个变量只读共享，调用方可以 errors.Is 比较。
var (
	ErrNotFound           = errs.New(errs.NotFound)
	ErrSamePlanUseRenewal = errs.Newf(errs.Conflict, "你已经有一份这个套餐，请续在原来那份上（链接不变），或选择另开一份")
	// ErrSamePlanUseStack 是一次性套餐已有同一个、没选「另开一份」：让用户选叠加到原来那一份还是另开一份
	ErrSamePlanUseStack = errs.Newf(errs.Conflict, "你已有这个一次性套餐，可以叠加到原来那一份，或选择另开一份")
	ErrOpenChange       = errs.Newf(errs.Conflict, "这份套餐还有未完成的续费、叠加或换套餐订单，请先付款或取消")
	ErrQuoteChanged     = errs.Newf(errs.QuoteChanged, "金额刚变了，请再确认一次")
	ErrBelowMinimum     = errs.Newf(errs.ValidationFailed, "应付金额低于支付渠道的最低付款额，请先充值或使用余额支付")
	ErrAlreadyPaid      = errs.Newf(errs.Conflict, "订单已支付，不能取消")
	ErrStateChanged     = errs.Newf(errs.Conflict, "订单状态已变化，请刷新后再操作")
	ErrNotPayable       = errs.Newf(errs.Conflict, "该订单当前状态不可支付")
	// ErrPlanRetired 是订单行套餐已归档（归档前下的待付单）：不再发起付款。
	// 用 order_lapsed（409，「这张单不能再付、只能取消」）而不是普通 conflict：
	// 用户端对普通 409 会刷新订单、仍待付就报「被新的发起取代」，盖掉这句话；
	// fields.reason 让用户端把按钮写成「取消这张订单」而不是「重新下单」。Fields 只读共享。
	ErrPlanRetired        = &errs.Error{Code: errs.OrderLapsed, Message: "套餐已停售，不能再付款，可以取消这张订单", Fields: map[string]string{"reason": "plan_archived"}}
	ErrNoExternalPayment  = errs.Newf(errs.Conflict, "该订单无需外部支付")
	ErrPaymentLapsed      = errs.Newf(errs.OrderLapsed, "这张订单已超过付款期限，请取消后重新下单")
	ErrMarkPaidZero       = errs.Newf(errs.Conflict, "这张订单不需要支付")
	ErrUnknownStatus      = errs.Newf(errs.BadRequest, "不支持的订单状态")
	ErrUnknownKind        = errs.Newf(errs.BadRequest, "不支持的订单类型")
	ErrUnknownSource      = errs.Newf(errs.BadRequest, "不支持的下单来源")
	ErrUnknownSort        = errs.Newf(errs.BadRequest, "不支持的排序方式")
	ErrPlanChangeSamePlan = errs.Newf(errs.Conflict, "与当前套餐相同，请使用续费或叠加")
	// ErrResetNotSold 是这份订阅的套餐不卖流量重置（Plan.ResetPrice 为空）
	ErrResetNotSold = errs.Newf(errs.Conflict, "这个套餐不提供流量重置")
	// ErrResetLimitReached、ErrResetLimitReachedOneTime 是本周期（订阅套餐）或有效期内（一次性套餐）的付费重置次数已到套餐上限。
	// 对外码是 conflict，fields.reason = reset_limit_reached 供前端区分
	ErrResetLimitReached = &errs.Error{Code: errs.Conflict, Message: "本期的流量重置次数已用完",
		Fields: map[string]string{"reason": "reset_limit_reached"}}
	ErrResetLimitReachedOneTime = &errs.Error{Code: errs.Conflict, Message: "有效期内的流量重置次数已用完",
		Fields: map[string]string{"reason": "reset_limit_reached"}}
	// ErrResetPeriodSwitching 是作依据的限额流量配额这一期已结束、滚动任务还没把它推到下一期（至多约 10 分钟）：
	// 这时清的是已结束那一期的用量，不卖。报价也回它（不是空数组），用户端据此提示稍后再来。文案避开用户端禁用词「周期」
	ErrResetPeriodSwitching = errs.Newf(errs.Conflict, "本期流量刚结束，正在换到下一期，请几分钟后再来重置")
	// errManualBelowMinimum 是后台待支付单应付低于最低额：用户付不了。带 fields.settlement，后台据它落到「结算方式」上
	errManualBelowMinimum = &errs.Error{Code: errs.ValidationFailed, Message: manualBelowMinimumMessage,
		Fields: map[string]string{"settlement": manualBelowMinimumMessage}}
	errOfflineNothingDue       = errs.Newf(errs.Conflict, "这张订单不需要支付，请改用赠送")
	errOfflineChangeNothingDue = errs.Newf(errs.Conflict, "原套餐的剩余价值已经抵完新价，这张单不需要支付，请改用赠送")
)

// manualBelowMinimumMessage 是后台待支付单低于最低额时落在「结算方式」上的话。
const manualBelowMinimumMessage = "应付金额低于支付渠道的最低付款额，用户无法在线支付，请改用赠送或线下已收款"

// Actor 是一次状态变化的操作者（写预留流水）。Kind 为 ActorUser、ActorAdmin 时 ID 必填。
type Actor struct {
	Kind string
	ID   *uuid.UUID
}

// Expect 是确认下单时前端带回的报价：AsOf 必须在 [now-10min, now] 内，三项金额任一与服务端重算不等回 409 quote_changed。
// 为 nil 时照常执行（余额同样经 PlanBalance 规范化）。
type Expect struct {
	AsOf           time.Time
	Total          decimal.Decimal
	BalanceApplied decimal.Decimal
	Payable        decimal.Decimal
}

// Checkout 是用户端三种建单入口共有的部分。
type Checkout struct {
	// UseBalance 是想用的余额（开关打开时前端传可用余额，关掉传 0）
	UseBalance decimal.Decimal
	CouponCode string
	Expect     *Expect
	// Origin 是请求自带的来源线索，建单时归类成订单的下单来源（source.go）
	Origin RequestOrigin
}

// Created 是建单的结果（用户端 201 响应的内容）。Status 为 pending_payment，或零元单、线下已收款当场履约后的 fulfilled。
// Total 是免掉零头之后的订单总额（与库里 total_amount 一致）。Change 只在换套餐单上非 nil。
type Created struct {
	OrderID uuid.UUID
	OrderNo string
	Total   decimal.Decimal
	// Discount 是券折扣（人工赠送是全额，与库里 discount_amount 一致）
	Discount       decimal.Decimal
	BalanceApplied decimal.Decimal
	Payable        decimal.Decimal
	// Waived 是免掉的零头（只有用户端换套餐会有）；对外的 discount_amount 也含它
	Waived decimal.Decimal
	Status string
	Change *ChangeAmounts
}

// ChangeAmounts 是换套餐单另给的两项：原订阅的剩余价值，与履约时退进余额的差额（降级才有）。
type ChangeAmounts struct {
	ProrationCredit decimal.Decimal
	BalanceRefund   decimal.Decimal
}

// CreatedReply 由 handler 提供：把建单结果做成幂等可重放的响应。service 在建单事务里调用它，
// ctx 里有幂等认领时随即 CompleteBound（资源 order），保证「订单落库」与「幂等完成」同一事务提交。
type CreatedReply func(Created) (idemsvc.Response, error)

// NewOrderInput 是用户端新购（POST /v1/orders）。
type NewOrderInput struct {
	PlanID  uuid.UUID
	PriceID uuid.UUID
	// NewCopy 为真是「另买一份」：已有可续的同款订阅套餐、或可叠加的同款一次性套餐，也照样新开
	NewCopy bool
	// Label 是新那一份的备注名（规范化见 subscription.NormalizeLabel）
	Label string
	Checkout
	Reply CreatedReply
}

// NodeOrderInput 是用户端买独立节点（POST /v1/orders/node）。PriceID 是节点商品的价格档；不支持优惠码。
// SubscriptionID 是节点放进哪一份（新买时用；为空取到期最晚的那份合格的）；续费沿用原来绑的那份，只有原来没绑时才用它。
type NodeOrderInput struct {
	PriceID        uuid.UUID
	SubscriptionID *uuid.UUID
	Checkout
	Reply CreatedReply
}

// RenewalOrderInput 是用户端续费（POST /v1/me/subscriptions/{id}/renew）。只许订阅套餐。
type RenewalOrderInput struct {
	SubscriptionID uuid.UUID
	// PriceID 为 nil 时续订阅当前的价格档
	PriceID *uuid.UUID
	Checkout
	Reply CreatedReply
}

// StackOrderInput 是用户端叠加（POST /v1/me/subscriptions/{id}/stack）：一次性套餐再买同一个，加到这一份上。
type StackOrderInput struct {
	SubscriptionID uuid.UUID
	// PriceID 为 nil 时取这个套餐当前唯一的在售价
	PriceID *uuid.UUID
	Checkout
	Reply CreatedReply
}

// ResetOrderInput 是用户端买流量重置（POST /v1/me/subscriptions/{id}/traffic-reset）。
type ResetOrderInput struct {
	SubscriptionID uuid.UUID
	Checkout
	Reply CreatedReply
}

// BoostOrderInput 是用户端买流量加油包（POST /v1/me/subscriptions/{id}/boost）：BoostBytes 选哪一档（字节数）。
type BoostOrderInput struct {
	SubscriptionID uuid.UUID
	BoostBytes     int64
	Checkout
	Reply CreatedReply
}

// TopupInput 是用户端充值（POST /v1/me/topups）。
type TopupInput struct {
	Amount decimal.Decimal
	Origin RequestOrigin
	Reply  TopupReply
}

// TopupCreated 是充值建单的结果。
type TopupCreated struct {
	OrderID uuid.UUID
	OrderNo string
	Amount  decimal.Decimal
}

// TopupReply 同 CreatedReply，用于充值。
type TopupReply func(TopupCreated) (idemsvc.Response, error)

// BalancePlan 是一单用多少余额、还要在线付多少。
type BalancePlan struct {
	// Applied 用掉的余额
	Applied decimal.Decimal
	// Payable 还需在线支付
	Payable decimal.Decimal
	// Kept 为了凑够支付最低额而少用、留在余额里的钱
	Kept decimal.Decimal
	// Forced 应付本身低于最低额且余额够付：只能全用余额付
	Forced bool
	// BelowMinimum 应付低于最低额、用尽余额仍付不了；只有换套餐零头能免
	BelowMinimum bool
	// SmallDue 剩下的零头已免掉（只有换套餐）
	SmallDue bool
	// Waived 免掉的零头
	Waived decimal.Decimal
}

// QuoteInput 是用户端统一报价（POST /v1/me/checkout/quote）。Action 取 new、renew、stack、change、reset
// （renew、stack、reset 要 SubscriptionID）。
type QuoteInput struct {
	Action         string
	SubscriptionID *uuid.UUID
	PlanID         *uuid.UUID
	// NodeProductID 是 QuoteNode 要报价的独立节点商品
	NodeProductID *uuid.UUID
	// BoostBytes 是 QuoteBoost 只报哪一档（字节数）；空 = 每档一条
	BoostBytes *int64
	CouponCode string
	NewCopy    bool
}

// 报价动作。
const (
	QuoteNew   = "new"
	QuoteRenew = "renew"
	// QuoteStack 是一次性套餐叠加到这一份：一条（套餐唯一的在售价），期末按 subscription.StackEnd 算
	QuoteStack = "stack"
	// QuoteNode 是买（或续）一个独立节点商品：商品每个在售价格档一条，期末从现在（续费从原授权到期日）起算
	QuoteNode   = "node"
	QuoteChange = "change"
	// QuoteReset 是买流量重置：这份订阅不卖重置时 Quotes 为空
	QuoteReset = "reset"
	// QuoteBoost 是买流量加油包：每档一条，这份订阅不卖时 Quotes 为空
	QuoteBoost = "boost"
)

// QuoteResult 是报价响应：Balance 是报价时的可用余额，MinPayment 是能在线付的最低额。
type QuoteResult struct {
	AsOf       time.Time
	Balance    decimal.Decimal
	MinPayment decimal.Decimal
	Quotes     []Quote
}

// Quote 是一条报价：一个（订阅，套餐，价格档）组合。
type Quote struct {
	SubscriptionID *uuid.UUID
	PlanID         *uuid.UUID
	// NodeProductID 只在独立节点报价上有值（此时 PriceID 是节点商品的价格档）
	NodeProductID *uuid.UUID
	PriceID       *uuid.UUID
	Interval      string
	IntervalCount int
	// BoostBytes 只在流量加油包报价上有值：这一档买下的流量字节数
	BoostBytes *int64
	// ValidityDays 是一次性价的有效天数（nil = 永久，订阅价也为 nil）
	ValidityDays *int
	Subtotal     decimal.Decimal
	// Discount 是券折扣
	Discount decimal.Decimal
	// CouponCode 是生效的优惠码；CouponError 是优惠码不能用的中文原因（不让整个报价失败）
	CouponCode  *string
	CouponError *string
	// Credit 是换套餐时原套餐剩余价值（其余动作为 0）；CreditDetail 是「怎么算的」，只有换套餐时非 nil
	Credit       decimal.Decimal
	CreditDetail *CreditDetail
	// ExtendDays 是迁入订阅估算抵扣超出新价的部分折成的延长天数（已含在 PeriodEnd 里），其余为 0
	ExtendDays     int
	Total          decimal.Decimal
	Refund         decimal.Decimal
	WithBalance    BalancePlan
	WithoutBalance BalancePlan
	PeriodStart    *time.Time
	PeriodEnd      *time.Time
	PreviousEnd    *time.Time
	// RenewalNotice 只在独立节点续费报价上可能非空：续了节点也用不上，付款前提示（subsvc.NodeRenewalNotice：
	// 名下没有能用的那份是第 90 项，原来那份最后一期流量用完是第 91 项）
	RenewalNotice subsvc.RenewalNotice
}

// PayInput 是用户端发起支付（POST /v1/orders/{id}/pay）。
type PayInput struct {
	ExpectedTotalCents *int64
	ReplaceIntentID    uuid.UUID
	OrderID            uuid.UUID
	Provider           string
	Method             string
	ReturnURL          string
}

// CancelInput 是取消订单。用户端：Admin=false，取消自己的单，原因固定 user_cancelled；
// 后台：Admin=true，ExpectedStateVersion 必填，Reason 5–500 字。
type CancelInput struct {
	OrderID              uuid.UUID
	Admin                bool
	ExpectedStateVersion *int64
	Reason               string
}

// CancelResult 是取消的结果。AlreadyTerminal 为真表示订单早已是同一终态（重复取消）。
type CancelResult struct {
	Order           OrderRow
	AlreadyTerminal bool
}

// QueryResult 是主动查单的结果（payment.Query 的结果加上查完后的订单状态）。
type QueryResult struct {
	OrderID         uuid.UUID
	OrderNo         string
	ProviderCode    string
	ChannelStatus   string
	Reconciled      bool
	AlreadyRecorded bool
	QuarantineKind  *string
	OrderStatus     string
}

// MarkPaidInput 是后台标记已支付（线下收款）。
type MarkPaidInput struct {
	OrderID   uuid.UUID
	Reason    string
	Reference string
}

// MarkPaidResult 是标记已支付的结果。
type MarkPaidResult struct {
	Processed      bool
	AlreadyHandled bool
	PaymentID      *uuid.UUID
	SubscriptionID *uuid.UUID
	LedgerTxnID    *uuid.UUID
}

// ExpireStats 是一轮超时释放的统计。
type ExpireStats struct {
	Scanned int
	Expired int
	Skipped int
	Failed  int
}

// OrderRow 是列表与详情共用的一行订单（金额是元，handler 换成分）。
type OrderRow struct {
	ID                uuid.UUID
	OrderNo           string
	UserID            uuid.UUID
	Kind              string
	Status            string
	Subtotal          decimal.Decimal
	Discount          decimal.Decimal
	ProrationCredit   decimal.Decimal
	Waived            decimal.Decimal
	Total             decimal.Decimal
	BalanceApplied    decimal.Decimal
	Payable           decimal.Decimal
	Paid              decimal.Decimal
	CouponID          *uuid.UUID
	CreatedBy         *uuid.UUID
	ManualReason      *string
	SubscriptionID    *uuid.UUID
	SubscriptionLabel *string
	StateVersion      int64
	ExpiresAt         time.Time
	PaidAt            *time.Time
	FulfilledAt       *time.Time
	CancelledAt       *time.Time
	ExpiredAt         *time.Time
	CancelReason      *string
	// Source、SourceDetail 是下单来源与明细（source.go）；历史单为空串
	Source       string
	SourceDetail string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// ItemRow 是一条订单行快照。Entitlements、Quotas 是快照的 JSON 数组原文。
type ItemRow struct {
	ID            uuid.UUID
	PriceID       *uuid.UUID
	PlanID        *uuid.UUID
	PlanVersionID *uuid.UUID
	NodeProductID *uuid.UUID
	Name          string
	PlanVersion   *int
	Interval      *string
	IntervalCount *int
	Entitlements  string
	Quotas        string
	Quantity      int
	UnitAmount    decimal.Decimal
	LineAmount    decimal.Decimal
	CreatedAt     time.Time
}

// ListFilter 是订单列表的筛选。用户端只用 Statuses、Limit、Offset（用户取自登录态）。
// Q 匹配订单号（包含，不分大小写）或用户邮箱（包含）；From、To 按 created_at 左闭右开。
type ListFilter struct {
	Statuses []string
	Kinds    []string // 只后台列表用：按订单种类筛选
	Sources  []string // 只后台列表用：按下单来源筛选（FilterSources）
	Sort     string   // 只后台列表用：SortCreated（缺省）或 SortAmount
	Asc      bool     // 升序；缺省降序
	UserID   *uuid.UUID
	Q        string
	From     *time.Time
	To       *time.Time
	Limit    int
	Offset   int
}

// MyOrderView 是「我的订单」的一行。ItemName 恒有值（充值单是「余额充值」），Cancellable 只在待支付时为真。
type MyOrderView struct {
	OrderRow
	PlanName         *string
	ItemName         string
	Interval         *string
	IntervalCount    *int
	Cancellable      bool
	HasPaymentIntent bool
}

// MyOrderCounts 是「我的订单」顶部的分组计数（按全部订单，不受状态筛选影响）：
// Open 待支付，Paid 已支付或已履约，Closed 已取消或已过期。
type MyOrderCounts struct {
	Open, Paid, Closed int64
}

// MyOrderList 是「我的订单」的一页。
type MyOrderList struct {
	Orders []MyOrderView
	Total  int64
	Counts MyOrderCounts
}

// PaymentLine 是用户端订单详情里的一笔收款。
type PaymentLine struct {
	Status       string
	Amount       decimal.Decimal
	CreatedAt    time.Time
	Method       *string
	ProviderName string
}

// MyOrderDetail 是用户端订单详情。
type MyOrderDetail struct {
	Order                 MyOrderView
	Items                 []ItemRow
	Payments              []PaymentLine
	CouponCode            *string
	SubscriptionPeriodEnd *time.Time
	// SurchargeKept 是套餐归档转余额（cancel_reason=plan_archived）时扣下不退的支付手续费合计；
	// 其余订单为 0。用户端据此决定写「付的钱已转入」还是「应付金额已转入（手续费不退）」。
	SurchargeKept decimal.Decimal
	// Change 只有换套餐单有：原订阅抵掉的钱（订单行上的 proration_credit_amount）与履约时退进余额的差额，
	// 与建单响应同一个算法（planChangeRefund，履约记 plan_change_refund 分录用的也是它）；其余种类为 nil。
	Change *ChangeAmounts
}

// AdminOrderView 是后台订单列表的一行。
type AdminOrderView struct {
	OrderRow
	UserEmail     string
	PlanName      *string
	Interval      *string
	IntervalCount *int
	ItemCount     int
	Manual        bool
	ProviderCode  *string
	ProviderName  *string
	// Method 是成功那笔收款的支付方式（payment 的支付摘要给）；没有收款为 nil
	Method *string
}

// AdminOrderList 是后台订单列表的一页。
type AdminOrderList struct {
	Orders []AdminOrderView
	Total  int64
}

// AdminOrderDetail 是后台订单详情。
type AdminOrderDetail struct {
	Order          AdminOrderView
	CreatedByEmail *string
	Items          []ItemRow
}

// PaidOrder 是结算成功时交给 PaidHook 的订单摘要。Total 是订单总额（含余额抵扣部分），佣金基数用它（Q3）。
type PaidOrder struct {
	OrderID   uuid.UUID
	OrderNo   string
	UserID    uuid.UUID
	Kind      string
	Total     decimal.Decimal
	Paid      decimal.Decimal
	PaidAt    time.Time
	PaymentID uuid.UUID
	// Reseller 是分销商渠道订单（channel = reseller 或 shop）：分销商永远不计邀请佣金（用户 11-24 定）。
	Reseller bool
	// ShopProfit 非 nil 是分站单（channel = shop）的利润（小计 − 下单时的拿货价，可为 0）：记成分销商（UserID）的分站收益
	ShopProfit *decimal.Decimal
}

// PaidHook 是结算成功后的可选回调（commission 在第四波实现）。在结算事务里调用：返回错误整笔结算回滚。
// 调用时机：只在收款结算（SettlePayment：渠道到账、后台标记已付）把订单转为 paid 时调用，
// 且 Kind 不是 topup、Total > 0。零应付的单（余额全额付、全额折扣）建单时当场履约，不计佣（产品决定），这里也不调用。
//
// 锁序约定：调用时本事务已持有订单、目标订阅、套餐 / 券与本单的账务科目（含平台收入科目 platform_revenue）。
// 实现方（commission）要锁的科目（推荐人余额、佣金科目等）必须排在平台收入科目之后锁，
// 不得先锁自己的科目再等平台收入，也不得回头锁套餐、券、订阅，否则会与别的结算成环（40P01）。
type PaidHook interface {
	OnOrderPaid(ctx context.Context, o PaidOrder) error
}

// CommissionRefunds 由 commission 实现：订单付了款又在同一事务里整单退回余额时，把这单冻结中的佣金转人工复核
// （只能作废），返回转了几条。在退款分录之后调（已持平台收入与买家余额，再锁条目行）。
type CommissionRefunds interface {
	FlagRefundedOrder(ctx context.Context, orderID uuid.UUID) (int, error)
}

// 落点（GET /v1/me/checkout/landings?plan_id=）：买某个套餐时这单能落到哪里，由用户选。
const (
	// LandingNew 是新开一份（POST /orders；已有同款时带 new_copy）
	LandingNew = "new"
	// LandingRenew 是续到同款订阅套餐的那一份（POST /me/subscriptions/{id}/renew）
	LandingRenew = "renew"
	// LandingStack 是叠加到同款一次性套餐的那一份（POST /me/subscriptions/{id}/stack）
	LandingStack = "stack"
	// LandingChange 是换掉另一份（POST /me/subscriptions/{id}/change-plan，带抵扣）
	LandingChange = "change"
)

// Landing 是一个落点选项。SubscriptionID 只在 renew、stack、change 时非 nil。
type Landing struct {
	Mode           string
	SubscriptionID *uuid.UUID
	// DisabledReason 不可选的原因（中文原话，用户端原样显示）；为空表示可选。目前只有新开一份在到了每人份数上限时不可选
	DisabledReason string
}

// Landings 是买 planID 的全部落点：new 恒在最前；同款订阅套餐给 renew，同款一次性套餐给 stack，别的未停用的给 change。
// 新开那项到了每人份数上限时带 DisabledReason，仍列出。
type Landings struct {
	Options []Landing
}
