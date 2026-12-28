// Package service 是 payment 模块的业务层：支付渠道、支付意图、回调入账、查单、迟到支付挂账。
// 别的模块只调本包；对外写方法都能在调用方事务里执行（ctx 里有事务就加入）。
package service

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/aegispanel/aegis/internal/module/payment/provider"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// ---------------------------------------------------------------------------
// 结算端口：由 order 实现、在构造时经 UseSettler 注册
// ---------------------------------------------------------------------------

// Settler 由 order 实现：在回调入账的同一事务里结算订单。
//
// 调用约定：
//   - 无论线上还是线下收款，Settler 都必须核对 Amount 等于订单应付；不一致返回普通错误（整笔入账回滚，渠道会重推）。
//   - 订单此刻不收这笔钱（已取消、超时、已付、订阅不再收）时返回 NotPayable(kind, orderStatus)，payment 转挂账。
//   - payment 调用前开了保存点：Settler 返回任何错误，payment 都先回滚到保存点，Settler 这次的写入（哪怕写了一半、
//     哪怕有语句已失败）一律撤销。返回 NotPayable 时 payment 接着在同一事务里记挂账；其他错误原样返回，整笔回滚。
//   - 锁序：Settler 先锁订单行；payment 在调它之前不锁意图（插收款时外键检查只对意图加 KEY SHARE）。
//   - 订单行套餐已归档时 SettlePayment 返回 NotPayable(CaseArchivedPlan, …)；payment 回滚保存点后（订单行锁随之释放）调
//     CloseArchivedOrder(orderID, settle)：Settler 重新锁订单行、释放预留与券，在释放余额冻结之前调 settle（payment 记挂账、
//     意图标成功、转入余额；orderStatus 是订单此刻的状态，记进挂账案），再释放余额冻结、作废其余在途意图、把订单关成取消。
//     订单已不是待付时只调 settle。
//   - 取消或超时后才到的款转入余额之后（同一事务），payment 在保存点里调 RepurchaseLate：关单不久的新购、续费单由 Settler
//     按原单原样新开一张、全额用余额付掉（用户 2026-11-10 定）。条件不成立回 Skipped（payment 回滚保存点，钱留在余额）；
//     返回错误同样只回滚保存点、记日志，不让这笔入账失败。
type Settler interface {
	SettlePayment(ctx context.Context, in SettleInput) error
	CloseArchivedOrder(ctx context.Context, orderID uuid.UUID, settle func(ctx context.Context, orderStatus string) error) error
	// CloseRefundedOrder 同 CloseArchivedOrder，只是取消原因记「渠道已退款」：退款通知先于付款成功到达时 payment 不调
	// SettlePayment，直接调它关单，settle 里记挂账（见 refund_first.go）
	CloseRefundedOrder(ctx context.Context, orderID uuid.UUID, settle func(ctx context.Context, orderStatus string) error) error
	RepurchaseLate(ctx context.Context, in LateRepurchase) (LateRepurchased, error)
}

// Alert 是一条要管理员人工处理的收款异常，进后台告警中心。Key 是去重键（同一条渠道事件只记一次），
// 正文只写渠道、收款与订单的 id 和金额，不写密钥与个人信息。
type Alert struct {
	Key    string
	Title  string
	Detail string
	Advice string
}

// Alerter 把收款异常记进后台告警中心（notify 实现）。在调用方事务里调，失败随事务回滚。
type Alerter interface {
	RaisePaymentAlert(ctx context.Context, a Alert) error
}

// LateRepurchase 是一笔已转入余额的迟到款：订单取消或超时之后才到。Amount 是转入余额的金额（实收 − surcharge）。
type LateRepurchase struct {
	OrderID uuid.UUID
	UserID  uuid.UUID
	Amount  decimal.Decimal
}

// LateRepurchased 是重买的结果：Skipped 非空表示没重买（原因只进日志）；否则 OrderID、OrderNo 是新开、已开通的那张单。
type LateRepurchased struct {
	OrderID uuid.UUID
	OrderNo string
	Skipped string
}

// SettleInput 是一笔已确认、已落库的收款。
// 这笔收款里属于订单的部分是 Amount（= 渠道实收 − Surcharge，有意图时等于意图快照里的订单应付，Settler 仍要核对它等于订单应付）；
// Surcharge 是向用户加收的支付手续费，不属于订单，由 Settler 原样交给账本单独记收入（ledger.OrderPaid.Surcharge、充值单的分录），
// 不计佣金、不改订单总额；渠道实收 = Amount + Surcharge，Fee 是渠道从实收里扣的成本。线下收款 Surcharge 恒为 0。
type SettleInput struct {
	OrderID      uuid.UUID
	PaymentID    uuid.UUID
	Amount       decimal.Decimal
	Fee          decimal.Decimal
	Surcharge    decimal.Decimal
	ProviderCode string
	Method       string
}

// errOrderNotPayable 是 NotPayableError 的哨兵；不导出，免得 Settler 返回不带挂账类型的裸哨兵（那会被当成普通错误回滚）。
var errOrderNotPayable = errors.New("payment: 订单不可付")

// CaseKind 是挂账类型。
type CaseKind string

const (
	CaseReleasedOrder          CaseKind = "released_order"          // 订单已取消或超时
	CaseExcessCapture          CaseKind = "excess_capture"          // 订单已经付过
	CaseIneligibleSubscription CaseKind = "ineligible_subscription" // 订阅已不收这笔续费或变更
	// CaseArchivedPlan 是订单行套餐已归档（归档前下单、归档后付款）：不开通，入账时由系统自动转入用户余额（用户 2026-10-16 定，迁移 00058）
	CaseArchivedPlan CaseKind = "archived_plan"
	// CaseRefundBeforeSuccess 是渠道的退款通知先于付款成功到达：不开通、不返佣，订单关成取消；此前的退款不小于实收时
	// 当场收口为原路退款，否则留在挂账等后台处理（用户 2026-12-08 定，迁移 00220）
	CaseRefundBeforeSuccess CaseKind = "refund_before_success"
)

// Valid 报告挂账类型是否在库里登记的 5 种之一。
func (k CaseKind) Valid() bool {
	switch k {
	case CaseReleasedOrder, CaseExcessCapture, CaseIneligibleSubscription, CaseArchivedPlan, CaseRefundBeforeSuccess:
		return true
	default:
		return false
	}
}

// NotPayableError 是 Settler 拒收一笔收款的原因；用 NotPayable 构造，用 errors.As 判断。
type NotPayableError struct {
	Kind CaseKind
	// Manual 为 true 时这笔迟到付款不自动转余额，留在挂账等后台处理（目前只有「注销账号时取消的订单」：账号已注销，钱不能进它的余额）。
	Manual bool
	// OrderStatus 是订单此刻的状态，记进挂账案；必须是前端 ORDER_STATUSES 里的值（后台挂账列表按它校验），由 order 保证。
	OrderStatus string
}

func (e *NotPayableError) Error() string {
	return "payment: 订单不可付（" + string(e.Kind) + "，订单状态 " + e.OrderStatus + "）"
}

// Is 让 errors.Is(err, errOrderNotPayable) 成立（包内用）。
func (e *NotPayableError) Is(target error) bool { return target == errOrderNotPayable }

// NotPayable 构造 Settler 的拒收错误。
func NotPayable(kind CaseKind, orderStatus string) error {
	return &NotPayableError{Kind: kind, OrderStatus: orderStatus}
}

// NotPayableManual 同 NotPayable，但这笔迟到付款必须留给后台人工处理，不自动转余额。
func NotPayableManual(kind CaseKind, orderStatus string) error {
	return &NotPayableError{Kind: kind, OrderStatus: orderStatus, Manual: true}
}

// ---------------------------------------------------------------------------
// 状态
// ---------------------------------------------------------------------------

// IntentStatus 是支付意图的状态。
type IntentStatus string

const (
	IntentRequiresAction IntentStatus = "requires_action"
	IntentSucceeded      IntentStatus = "succeeded"
	IntentCancelled      IntentStatus = "cancelled"
	IntentExpired        IntentStatus = "expired"
)

// LateStatus 是挂账案的状态。
type LateStatus string

const (
	LateSuspense LateStatus = "suspense"
	LateApplied  LateStatus = "applied"
	LateRefunded LateStatus = "refunded" // 渠道已原路退款（00132）
)

// ChannelStatus 是主动查单时渠道侧的支付状态。
type ChannelStatus string

const (
	ChannelPaid     ChannelStatus = "paid"
	ChannelUnpaid   ChannelStatus = "unpaid"
	ChannelNotFound ChannelStatus = "not_found"
)

// 适配器名。
const (
	AdapterEpay         = "epay"
	AdapterBTCPay       = "btcpay"
	AdapterCoinPayments = "coinpayments"
	AdapterCoinbase     = "coinbase"
	AdapterOffline      = "offline"
)

// OnlineAdapters 是后台能新建、编辑的在线渠道类型。
var OnlineAdapters = []string{AdapterEpay, AdapterBTCPay, AdapterCoinPayments, AdapterCoinbase}

// OfflineProviderCode 是迁移里种下的线下收款渠道。
const OfflineProviderCode = "offline"

// OfflineMethod 是线下收款记在 payments.method 上的方式。
const OfflineMethod = "offline"

// ValidEpayMethod 判断易支付的「支付类型」写得对不对。类型自由填写（用户 2026-11-05 定，照 Xboard）：
// alipay、wxpay、qqpay，或接 GMPay 这类自建 USDT 网关时的「币.链」选择器（usdt.binance、usdt.polygon）。
// 小写字母开头，只含小写字母、数字、下划线，至多一个点号，总长至多 32；offline 是线下收款的保留值，不能当渠道方式。
func ValidEpayMethod(m string) bool {
	return len(m) <= 32 && m != OfflineMethod && epayMethodPattern.MatchString(m)
}

var epayMethodPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*([.][a-z0-9_]+)?$`)

// ---------------------------------------------------------------------------
// 渠道
// ---------------------------------------------------------------------------

type RouteHealth struct {
	Method, State, Reason      string
	Weight, Samples, Successes int
	LastIssueAt                *time.Time
}

// ProviderView 是后台渠道卡的一行。密钥与 Webhook 密钥只写不读：读接口只给 HasCredentials、HasWebhookSecret 两个标记
// 和两项的末 4 位与修改记录（Key、WebhookSecret），明文不出 service（编辑时留空表示不改）。商户号不是秘密（易支付的 pid、BTCPay 的 Store ID、CoinPayments 的 Client ID
// 本来就出现在付款链接、收银台地址或请求头里），照常回显，管理员据此核对配的是哪个商户。
type ProviderView struct {
	Routes           []RouteHealth
	RoutingRole      string
	ID               uuid.UUID
	Code             string
	Adapter          string
	DisplayName      string
	Enabled          bool
	AcceptingNew     bool
	HasCredentials   bool
	BaseURL          string
	SubmitPath       string
	APIPath          string
	Methods          []string
	DefaultMethod    string
	AllowPrivateHost bool
	MinAmount        decimal.Decimal
	FeeFixed         decimal.Decimal
	FeePercent       decimal.Decimal
	HasWebhookSecret bool
	// Key、WebhookSecret 是两项密钥的末 4 位与修改记录；没设为 nil
	Key, WebhookSecret *SecretInfo
	// MerchantID 是解封后的商户号；凭据解不开时留空，HasCredentials 仍照实。
	MerchantID   string
	NotifyDomain string // 渠道单独的回调域名，空 = 全局前缀
	NotifyURL    string // 渠道回调地址，按回调前缀设置拼好；线下渠道为空
	// Today 是站点时区今天成功入账的金额。
	Today decimal.Decimal
	// SuccessRate24h 是近 24 小时进入终态的意图里成功的比例；没有样本为 nil。
	SuccessRate24h *float64
	// LastCallbackAt 是最近一条渠道事件的接收时间。
	LastCallbackAt *time.Time
	// DeletedAt 非空是已删除（软删：不收新单，在途回调照常入账）；DeletedByEmail 是删的管理员（账号已删为 nil）
	DeletedAt      *time.Time
	DeletedByEmail *string
}

// ProviderSettings 是建与改共用的可写字段。
type ProviderSettings struct {
	DisplayName      string
	BaseURL          string
	SubmitPath       string
	APIPath          string
	Methods          []string
	DefaultMethod    string
	AllowPrivateHost bool
	// MinAmount 是最低付款额（元，0.01–1000.00）；零值表示新建用默认 1.00、编辑保留原值。
	MinAmount decimal.Decimal
	// FeeFixed 固定手续费（元，0–1000）；nil 表示新建取 0、编辑不改。
	FeeFixed *decimal.Decimal
	// FeePercent 比例手续费（%，0–100，最多两位小数）；nil 同上。
	FeePercent *decimal.Decimal
	// MerchantID 与 Key：易支付是 pid 与商户密钥，BTCPay 是 Store ID 与 API Key，CoinPayments 是 Client ID 与 Client Secret，Coinbase 没有商户号（只有 Key = API Key）；新建必填、编辑留空表示不改。Key 只写不读。
	MerchantID string
	Key        string
	// WebhookSecret 只写不读：BTCPay、Coinbase 的 Webhook 密钥；编辑留空表示不改。
	WebhookSecret string
	// NotifyDomain 是这个渠道单独的回调域名（scheme://host[:port]，不带路径）；空 = 沿用全局回调前缀。
	NotifyDomain string
}

// CreateProviderInput 是新建渠道的入参。新建的渠道「已启用、暂停收新单」。
type CreateProviderInput struct {
	Code    string
	Adapter string
	ProviderSettings
}

// ProviderWriteResult 是建、改渠道的结果。
type ProviderWriteResult struct {
	ID                 uuid.UUID
	Code               string
	CredentialsChanged bool
}

// PaymentMethod 是用户端可选的一种支付方式；Method 为空串表示交给渠道决定。
type PaymentMethod struct {
	Provider    string
	DisplayName string
	Method      string
	routingRole string
	FeeFixed    decimal.Decimal
	FeePercent  decimal.Decimal
	// MinAmount 渠道的最低付款额（元）：订单应付低于它时这个方式付不了（发起支付回 below_method_minimum）。
	MinAmount decimal.Decimal
	Fee       *decimal.Decimal // 调用方给了应付金额时才有：这次的手续费
	Total     *decimal.Decimal // 调用方给了应付金额时才有：合计
}

// ---------------------------------------------------------------------------
// 支付意图与入账
// ---------------------------------------------------------------------------

// CreateIntentInput 是 order 发起支付的入参。order 已锁住订单行、核过订单可付；payment 不反查订单。
type CreateIntentInput struct {
	ExpectedTotal   *decimal.Decimal
	ReplaceIntentID uuid.UUID
	OrderID         uuid.UUID
	OrderNo         string
	UserID          uuid.UUID
	Amount          decimal.Decimal // 订单应付（外部支付部分），> 0；手续费由 payment 按渠道配置加在上面
	ProviderCode    string
	Method          string // 渠道内方式；空串取渠道默认
	Title           string // 收银台商品名
	ReturnURL       string // 付完回跳地址；不是本站地址时改用缺省
	// ReturnURLTrusted 为真时回跳地址由调用方自己拼（分销商分站：分销专用订阅域名或他绑定的店铺域名），原样用、不按站点别名核对
	ReturnURLTrusted bool
	ClientIP         string
	ExpiresAt        *time.Time // 订单付款期限；意图有效期取它与 30 分钟里较早的
}

// IntentResult 是收银台跳转信息。
type IntentResult struct {
	IntentID    uuid.UUID
	OutTradeNo  string
	HTTPMethod  string
	RedirectURL string
	FormFields  map[string]string
	Amount      decimal.Decimal // 这次要付的总额 = 订单应付 + Surcharge
	Surcharge   decimal.Decimal
	ExpiresAt   *time.Time
	// Reused 为 true 表示复用了同渠道、同方式的在途意图。
	Reused bool
	// Display 非空表示付款信息要在页内显示（链上 USDT）；取不到时为空，用户端退回收银台地址。
	Display *provider.Display
	// DisplayQR 是 Display.Address 的二维码（data:image/png;base64,…）；没有 Display 或画不出来为空串。
	DisplayQR string
}

// RecordResult 是一笔收款（回调、查单补记、线下收款）的入账结果。
// Processed 与 AlreadyHandled 互斥：前者这次推进了业务（结清订单或进了挂账），后者这笔钱此前已入账。
type RecordResult struct {
	Processed       bool
	AlreadyHandled  bool
	SignatureFailed bool
	PaymentID       uuid.UUID // AlreadyHandled 时是此前那一笔
	// QuarantineKind 非空表示没有结清订单，而是进了挂账。
	QuarantineKind CaseKind
	// LedgerTxnID 只在进挂账时有值（late_payment_suspense 交易）；结清订单的账由 order 记。
	LedgerTxnID uuid.UUID
}

// OfflineInput 是一笔线下收款（后台「标记已支付」、人工单「线下已收款」）。
type OfflineInput struct {
	OrderID   uuid.UUID
	OrderNo   string
	UserID    uuid.UUID
	Amount    decimal.Decimal
	Reference string // 线下凭证号：同一张凭证不能入账两次
	Reason    string
}

// QueryResult 是一次主动查单的结果；订单状态由 order 自己补。
type QueryResult struct {
	Unverified      bool // 任一历史付款无法核实，普通查单仍可展示最新结果，但不得换通道。
	IntentID        uuid.UUID
	OrderID         uuid.UUID
	OrderNo         string
	ProviderCode    string
	ChannelStatus   ChannelStatus
	Reconciled      bool // 这次查单补记了一笔此前没记上的钱
	AlreadyRecorded bool // 渠道说的那笔钱此前已入账
	QuarantineKind  CaseKind
}

// PatrolStats 是一轮巡检的计数。
type PatrolStats struct {
	Queried    int
	Reconciled int
	Failed     int
}

// ---------------------------------------------------------------------------
// 挂账
// ---------------------------------------------------------------------------

// LateCase 是后台挂账列表的一行。
type LateCase struct {
	ID               uuid.UUID
	Kind             CaseKind
	Status           LateStatus
	Amount           decimal.Decimal
	OrderID          uuid.UUID
	OrderNo          string
	OrderStatus      string
	UserID           uuid.UUID
	UserEmail        string
	ReceivedAt       time.Time
	ResolvedAt       *time.Time
	ResolutionReason *string
}

// LateList 是挂账列表与待处理合计。
type LateList struct {
	Cases   []LateCase
	Total   int64
	Pending decimal.Decimal
}

// ---------------------------------------------------------------------------
// 给 order 拼订单详情与列表
// ---------------------------------------------------------------------------

// IntentView 是订单的一次支付尝试。
type IntentView struct {
	ID           uuid.UUID
	ProviderCode string
	ProviderName string
	OutTradeNo   string
	ProviderRef  *string
	Method       string
	Amount       decimal.Decimal
	Surcharge    decimal.Decimal // Amount 里包含的用户手续费
	Status       IntentStatus
	ExpiresAt    *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// PaymentView 是订单的一笔收款。
type PaymentView struct {
	ID                uuid.UUID
	IntentID          *uuid.UUID
	ProviderCode      string
	ProviderName      string
	ProviderPaymentID string
	Amount            decimal.Decimal
	Surcharge         decimal.Decimal // Amount 里包含的用户手续费
	Fee               decimal.Decimal
	Status            string
	Method            *string
	PaidAt            time.Time
}

// OrderHistory 是一张订单的支付尝试与收款（都按时间倒序）。
type OrderHistory struct {
	Intents  []IntentView
	Payments []PaymentView
}

// OrderPaymentSummary 是订单列表上的支付摘要。
type OrderPaymentSummary struct {
	HasIntent bool
	// 渠道：有收款取最近一笔收款的渠道，否则取最近一次支付尝试的渠道；都没有为 nil。
	ProviderCode *string
	ProviderName *string
	// Method 是成功那笔收款的支付方式（alipay、wxpay、offline 等，渠道给什么记什么）；没有收款或没记方式为 nil。
	Method *string
	// ProviderPaymentID 是最近一笔收款的渠道单号；没有收款为 nil（据此区分「渠道是收款的」还是「只是发起过支付」）。
	ProviderPaymentID *string
}

// ---------------------------------------------------------------------------
// 错误
// ---------------------------------------------------------------------------

var (
	// ErrProviderNotFound 是渠道代码不存在（或不是能在线支付的渠道）。
	ErrProviderNotFound = errs.Newf(errs.NotFound, "未知的支付渠道")
	// ErrProviderDisabled 是渠道被管理员停用。
	ErrProviderDisabled = errs.Newf(errs.Unavailable, "该支付渠道已停用，请更换其他支付方式")
	// ErrProviderPaused 是渠道暂停收新单。
	ErrProviderPaused = errs.Newf(errs.Unavailable, "该支付渠道暂停收单，请稍后再试或更换渠道")
	// ErrAmountMismatch 是渠道报来的金额与支付意图快照不一致，整笔拒收。
	ErrAmountMismatch = errs.Newf(errs.Conflict, "支付金额与订单不一致")
	// ErrNeverPaid 是订单从没发起过支付，无从查单。
	ErrNeverPaid = errs.Newf(errs.Conflict, "该订单从未发起过支付，无法向渠道查单")
	// ErrCaseResolved 是挂账已经处理过。
	ErrCaseResolved = errs.Newf(errs.Conflict, "这笔挂账已经处理过了")
	// ErrPaymentReused 是渠道流水号（或线下凭证号）已用于别的订单。
	ErrPaymentReused = errs.Newf(errs.Conflict, "凭证号已用于其他订单")
)

// errBelowMethodMinimum 是应付低于所选渠道的最低额：换一种付款方式还能付，所以用独立码（用户端对普通 409 会当成「被新的发起取代」去重试）。
func errBelowMethodMinimum(min decimal.Decimal) error {
	return errs.Newf(errs.BelowMethodMinimum, fmt.Sprintf("这个付款方式最低付 ¥%s，请换一种付款方式", min.StringFixed(2)))
}
