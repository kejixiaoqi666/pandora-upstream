// Package service 是 order 模块的业务层：报价、落点、下单（新购、续费、叠加、换套餐、流量重置、充值）、结算编排（实现 payment 的 Settler）、
// 取消与超时释放、我的订单与后台订单。别的模块只调本包。
//
// 锁序（全模块同向，避免 40P01）：订单 → 订阅 → 套餐行 → 券 → 账务科目（用户余额、冻结、平台收入、渠道）。
// 开了购买限制时，用户端建单在 place 开头（锁订阅或套餐行之后、锁券之前）拿本人的建单咨询锁 order:purchases:<用户 id>，只有 place 拿它、且总在锁券之前，与结算、取消不交叉。
// 建单没有订单锁：续费、叠加、换套餐、流量重置先锁订阅，新购先锁套餐行（catalog.Offer Lock）；结算、取消、超时先锁订单。
// 结算先确认预留（券）再记账，见 SettlePayment。
// 下单事务里一律先插订单行，再调 promo.Reserve、ledger.HoldForOrder 等（它们的 order_id 有外键）。
// 带券时插订单之前先 promo.Lock 把券行锁成 FOR UPDATE：订单 coupon_id 的外键检查给券行加 KEY SHARE，
// 若之后才由 Reserve 升级成 FOR UPDATE，同券并发建单会各拿着 KEY SHARE 互等。新购的套餐行只是 FOR SHARE，挡不住同套餐并发。
package service

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	"github.com/aegispanel/aegis/internal/module/order/repo"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	promosvc "github.com/aegispanel/aegis/internal/module/promo/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/tx"
	"github.com/aegispanel/aegis/internal/pkg/webhookevents"
)

// txRunner 是 *tx.Manager 的事务入口。
type txRunner interface {
	Do(ctx context.Context, fn func(ctx context.Context) error) error
}

// Catalog 是 catalog service 用到的面。
type Catalog interface {
	Offer(ctx context.Context, priceID uuid.UUID, req catalogsvc.OfferRequest) (catalogsvc.Offer, error)
	PlanOffers(ctx context.Context, planID uuid.UUID, req catalogsvc.OfferRequest) (catalogsvc.OfferPlan, error)
	ListOffers(ctx context.Context, req catalogsvc.OfferRequest) ([]catalogsvc.OfferPlan, error)
	// GetPlan 是后台套餐详情（含全部价格档）：人工开单预览用它确认套餐存在、取价格档
	GetPlan(ctx context.Context, planID uuid.UUID) (catalogsvc.PlanDetail, error)
	// PlansByIDs 也是流量重置价与次数上限的来源（Plan.ResetPrice、Plan.ResetLimit）
	PlansByIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]catalogsvc.Plan, error)
	VersionsByIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]catalogsvc.Version, error)
	// PricesByIDs 读价格档（含已归档；价格行不可改，履约时据订单行的 price_id 取一次性价的有效天数）
	PricesByIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]catalogsvc.Price, error)
	// 独立节点商品（表属 catalog）：用户端列表、报价取商品与价格档、建单按价格档取价（核过能卖）、付款时查是否下架
	ListNodeProducts(ctx context.Context) ([]catalogsvc.NodeProduct, error)
	NodeProduct(ctx context.Context, id uuid.UUID) (catalogsvc.NodeProduct, error)
	NodeProductOffer(ctx context.Context, priceID uuid.UUID, lock bool) (catalogsvc.NodeOffer, error)
	NodeProductArchived(ctx context.Context, productID uuid.UUID) (bool, error)
	// PlanDeleted 报告订单行的套餐此刻是否已删除（共享锁，付款与结算时判）
	PlanDeleted(ctx context.Context, planID uuid.UUID) (bool, error)
	// 删节点（node_sales.go）：这个节点的商品，删除事务里把在售的一次下架
	NodeProductsOfNode(ctx context.Context, nodeID uuid.UUID) ([]catalogsvc.NodeProductRef, error)
	ArchiveNodeProductsOfNode(ctx context.Context, nodeID uuid.UUID) (int, error)
}

// Ledger 是 ledger service 用到的面。
type Ledger interface {
	Balance(ctx context.Context, userID uuid.UUID) (decimal.Decimal, error)
	HoldForOrder(ctx context.Context, in ledgersvc.HoldInput) (ledgersvc.Hold, error)
	ReleaseOrderHold(ctx context.Context, orderID uuid.UUID, memo string) (bool, error)
	CaptureFromBalance(ctx context.Context, in ledgersvc.HoldInput) (ledgersvc.Hold, uuid.UUID, error)
	PostOrderPaid(ctx context.Context, p ledgersvc.OrderPaid) (uuid.UUID, error)
	Post(ctx context.Context, p ledgersvc.Posting) (uuid.UUID, error)
	// SourcesPosted 报告这些来源里哪些已记过这种交易（删节点算退款时排除已整单退回的节点单）
	SourcesPosted(ctx context.Context, kind ledgersvc.Kind, sourceType string, sourceIDs []uuid.UUID) (map[uuid.UUID]bool, error)
}

// Promo 是 promo service 用到的面。
type Promo interface {
	Evaluate(ctx context.Context, code string, t promosvc.Target) (*promosvc.Applied, error)
	Lock(ctx context.Context, code string) error
	Reserve(ctx context.Context, code string, t promosvc.Target, o promosvc.OrderRef) (*promosvc.Applied, error)
	Release(ctx context.Context, orderID uuid.UUID, reason string) error
	Capture(ctx context.Context, orderID uuid.UUID) error
	Codes(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
}

// Subscriptions 是 subscription service 用到的面。
type Subscriptions interface {
	Get(ctx context.Context, id uuid.UUID, owner *uuid.UUID) (subsvc.Subscription, error)
	Lock(ctx context.Context, id uuid.UUID, owner *uuid.UUID) (subsvc.Subscription, error)
	ByUser(ctx context.Context, userID uuid.UUID) (subsvc.UserSubscriptions, error)
	// RenewableForPlan 是本人这个套餐还没停用的一份（订阅套餐可续、一次性套餐可叠加）
	RenewableForPlan(ctx context.Context, userID, planID uuid.UUID, lock bool) (subsvc.Subscription, bool, error)
	Provision(ctx context.Context, in subsvc.Provision) (subsvc.Subscription, error)
	Renew(ctx context.Context, in subsvc.Renewal) (subsvc.RenewalResult, error)
	// Stack 是一次性套餐叠加单的履约
	Stack(ctx context.Context, in subsvc.Stacking) (subsvc.RenewalResult, error)
	ChangePlan(ctx context.Context, in subsvc.PlanChange) (subsvc.PlanChangeResult, error)
	Quotas(ctx context.Context, subID uuid.UUID) ([]subsvc.Quota, error)
	// ResetTraffic 把订阅当期已用流量清零（与后台手动重置、礼品卡同一个方法），流量重置单履约时调，Reason 用 subsvc.ResetOrder
	ResetTraffic(ctx context.Context, in subsvc.TrafficReset) (int64, error)
	// GrantBonus 把买到的流量加到订阅本期的 bonus_value（流量加油包单履约时调，Source 用 subsvc.BonusBoost）
	GrantBonus(ctx context.Context, in subsvc.BonusGrant) (int64, error)
	// ResetsUsed 是本周期（订阅套餐）或有效期内（一次性套餐）已付费重置的次数：建流量重置单时与 Plan.ResetLimit 比
	ResetsUsed(ctx context.Context, subID uuid.UUID) (int, error)
	// PeriodOrderIDsBySubscriptions 是每份订阅本周期的付费来源订单（按发生先后）：换套餐折算剩余价值的基数
	PeriodOrderIDsBySubscriptions(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID][]uuid.UUID, error)
	// ImportedSubscriptions 判断订阅本周期是不是从旧系统迁入的：迁入的没有本站付费订单，换套餐按估算折算（见 change_estimate.go）
	ImportedSubscriptions(ctx context.Context, subIDs []uuid.UUID) (map[uuid.UUID]bool, error)
	// HeldCountsByUser 是每个用户手里还算一份的订阅数（生效的加能续回的）：下单检查每人订阅数上限
	HeldCountsByUser(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]int, error)
	// NodeBindTarget 定一次独立节点新买落到买家的哪一份（requested 为空取到期最晚的合格那份），不合格回 422、一份都没有回 409
	NodeBindTarget(ctx context.Context, userID, nodeID uuid.UUID, productPlan, requested *uuid.UUID) (uuid.UUID, error)
	// HeldNodeGrants 是买家此刻持有的有效独立节点授权：节点 id → 持有情况（用户端商品列表）
	HeldNodeGrants(ctx context.Context, userID uuid.UUID) (map[uuid.UUID]subsvc.HeldNodeGrant, error)
	// NodeGrantHolding 是买家在这个节点上的有效授权（不加锁；到期未翻状态的当没有）：取价与报价用
	NodeGrantHolding(ctx context.Context, nodeID, userID uuid.UUID) (subsvc.HeldNodeGrant, bool, error)
	// LockNodePurchase 建节点购买单时按 id 顺序锁齐要放进的那份与能改放过去的各份订阅、再锁这个节点上的授权，返回锁后的持有情况
	// （锁到提交）与带着这组锁的 ctx：同一事务里当场履约要用这个 ctx，履约只从这组里挑、不再锁新的订阅
	LockNodePurchase(ctx context.Context, userID, nodeID, subscriptionID uuid.UUID) (context.Context, subsvc.HeldNodeGrant, bool, error)
	// LockNodePurchaseSubs 节点购买单结算记账前按 id 顺序先锁齐履约可能用到的订阅（不锁授权行），返回带着这组锁的 ctx 供 ApplyNodePurchase 复用
	LockNodePurchaseSubs(ctx context.Context, userID, nodeID uuid.UUID, subscriptionID *uuid.UUID) (context.Context, error)
	// ApplyNodePurchase 是独立节点购买付款后的履约：新建或顺延授权；原来那份锁后用不上就改放到生效中的那份；返回实际加上的那一段与
	// 授权实际放着的那份（没放为 nil；长期有效的授权上什么也不做时第二个返回值为假）
	ApplyNodePurchase(ctx context.Context, in subsvc.NodePurchase) (subsvc.NodePurchaseApplied, bool, error)
	// NodeRenewalNotice 报告续费这个节点之后会不会用不上（不加锁）：报价据此提示
	// metered 为真表示商品带每月流量（00183），节点不用套餐流量
	NodeRenewalNotice(ctx context.Context, userID, nodeID uuid.UUID, bound *uuid.UUID, metered bool) (subsvc.RenewalNotice, error)
	// LockReseller 锁住 owner 名下的一份分销订阅（分销续费、销毁退款先锁它；零售的 Lock 碰不到分销订阅）
	LockReseller(ctx context.Context, id, owner uuid.UUID) (subsvc.Subscription, error)
	// ResellerDestroy 停掉 owner 名下的一份分销订阅（退款由 order 在同一事务里记）
	ResellerDestroy(ctx context.Context, id, owner uuid.UUID, actor subsvc.Actor) error
	// 分销礼品卡：没取出过的卡退款时锁住那份、按原价退，再停掉（见 reseller_gift_card.go）
	LockGiftCard(ctx context.Context, id, owner uuid.UUID) (subsvc.Subscription, error)
	GiftCardVoid(ctx context.Context, id, owner uuid.UUID, actor subsvc.Actor) error
	// 删节点（node_sales.go）：节点上没收回的授权、每人上一条授权结束的时刻、一并收回
	NodeGrantsOnNode(ctx context.Context, nodeID uuid.UUID) ([]subsvc.NodeGrant, error)
	NodeGrantPriorEnds(ctx context.Context, nodeID uuid.UUID) (map[uuid.UUID]time.Time, error)
	RevokeNodeGrantsOnNode(ctx context.Context, nodeID uuid.UUID, nodeName string) ([]subsvc.NodeGrant, error)
}

// Payments 是 payment service 用到的面。
type Payments interface {
	BeginIntent(ctx context.Context, in paymentsvc.CreateIntentInput) (paymentsvc.IntentDraft, error)
	CompleteIntent(ctx context.Context, d paymentsvc.IntentDraft) (paymentsvc.IntentResult, error)
	CloseOrderIntents(ctx context.Context, orderID uuid.UUID, to paymentsvc.IntentStatus) (int64, error)
	RecordOffline(ctx context.Context, in paymentsvc.OfflineInput) (paymentsvc.RecordResult, error)
	Query(ctx context.Context, orderID uuid.UUID) (paymentsvc.QueryResult, error)
	OrderHistory(ctx context.Context, orderID uuid.UUID) (paymentsvc.OrderHistory, error)
	OrderSummaries(ctx context.Context, orderIDs []uuid.UUID) (map[uuid.UUID]paymentsvc.OrderPaymentSummary, error)
	MinPayment(ctx context.Context) (decimal.Decimal, error)
}

// Users 是 identity service 用到的面。
type Users interface {
	Emails(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	IDsByEmail(ctx context.Context, q string, limit int) ([]uuid.UUID, error)
	// IsDeleted 报告用户是否已注销（不存在回 false），读时给用户行加共享锁并持有到事务提交：
	// 下单、开单的事务一开头先调它，与注销互斥（见 rejectDeleted）。
	IsDeleted(ctx context.Context, userID uuid.UUID) (bool, error)
}

// idempotency 是 idempotency service 的业务事务内完成。
type idempotency interface {
	CompleteBound(ctx context.Context, c *idemsvc.Claim, r idemsvc.Response, res idemsvc.Resource) error
}

// auditWriter 是 audit service 的写入面。
type auditWriter interface {
	Write(ctx context.Context, e auditsvc.Event) error
}

// Service 是 order 模块对外的业务入口；同时实现 paymentsvc.Settler。
type Service struct {
	repo        *repo.Repo
	tx          txRunner
	events      webhookevents.Emitter // 插件钩子出站事件，装配时注入（webhook_events.go）
	catalog     Catalog
	ledger      Ledger
	promo       Promo
	subs        Subscriptions
	payments    Payments
	users       Users
	idem        idempotency
	audit       auditWriter
	hook        PaidHook           // UsePaidHook 注入，可为 nil
	limits      PurchaseLimits     // UsePurchaseLimits 注入；nil 时不限（测试）
	sourceRules OrderSourceRules   // UseOrderSourceRules 注入（source.go）；nil 时来源不认客户端（测试）
	switches    FeatureSwitches    // UseSwitches 注入（feature_release.go）；nil 时发布开关按打开（测试）
	pending     PendingNotifier    // UsePendingNotifier 注入（manual_notify.go）
	alerts      paymentsvc.Alerter // UseAlerts 注入（node_refund.go）：单买节点履约为空退款后记告警中心
	refunds     CommissionRefunds  // UseCommissionRefunds 注入（node_refund.go）：退款后把这单的佣金转复核
	nodeRefund  NodeRefundNotifier // UseNodeRefundNotifier 注入（node_sales.go）；nil 时不通知（测试）
	now         func() time.Time
	rt          *realtime.Publisher // 实时推送，装配时注入（realtime.go）；nil 时不推
}

var _ paymentsvc.Settler = (*Service)(nil)

// New 构造 order service。构造后由 app 调 paymentSvc.UseSettler(orderSvc)。
func New(r *repo.Repo, txm *tx.Manager, catalog *catalogsvc.Service, ledger *ledgersvc.Service,
	promo *promosvc.Service, subs *subsvc.Service, payments *paymentsvc.Service,
	users *identitysvc.Service, idem *idemsvc.Service, audit *auditsvc.Service) *Service {
	return &Service{
		repo:     r,
		tx:       txm,
		catalog:  catalog,
		ledger:   ledger,
		promo:    promo,
		subs:     subs,
		payments: payments,
		users:    users,
		idem:     idem,
		audit:    audit,
		now:      time.Now,
	}
}

// UsePaidHook 注册结算成功回调（commission）；只在启动装配时调用（不并发安全）。
func (s *Service) UsePaidHook(h PaidHook) { s.hook = h }

// clock 取当前时间（UTC）。
func (s *Service) clock() time.Time { return s.now().UTC() }

// completeCreate 在建单事务里把幂等认领完成并绑定到订单；ctx 里没有认领（测试、内部调用）时什么都不做。
func (s *Service) completeCreate(ctx context.Context, orderID uuid.UUID, build func() (idemsvc.Response, error)) error {
	claim, ok := idemsvc.ClaimFrom(ctx)
	if !ok || build == nil {
		return nil
	}
	resp, err := build()
	if err != nil {
		return errs.Wrap(errs.Internal, err)
	}
	return s.idem.CompleteBound(ctx, claim, resp, idemsvc.Resource{Type: ResourceOrder, ID: orderID})
}

// principal 取 ctx 里的登录主体；没有主体回 401。
func principal(ctx context.Context) (authn.Principal, error) {
	p, ok := authn.From(ctx)
	if !ok || p.UserID == uuid.Nil {
		return authn.Principal{}, errs.New(errs.Unauthorized)
	}
	return p, nil
}

// customerUser 取用户端登录用户的 ID（用户端接口用；后台会话也有 UserID，但用户端路由只挂用户端鉴权）。
func customerUser(ctx context.Context) (uuid.UUID, error) {
	p, err := principal(ctx)
	if err != nil {
		return uuid.Nil, err
	}
	return p.UserID, nil
}

// adminPrincipal 取后台登录主体；不是后台会话回 403。
func adminPrincipal(ctx context.Context) (authn.Principal, error) {
	p, err := principal(ctx)
	if err != nil {
		return p, err
	}
	if p.Audience != authn.AudienceAdmin {
		return p, errs.New(errs.Forbidden)
	}
	return p, nil
}

// actorFrom 把登录主体转成预留流水上的操作者（后台 admin、用户端 user）。
func actorFrom(p authn.Principal) Actor {
	id := p.UserID
	if p.Audience == authn.AudienceAdmin {
		return Actor{Kind: ActorAdmin, ID: &id}
	}
	return Actor{Kind: ActorUser, ID: &id}
}

// MissingPorts 返回还没注入的必需端口名（装配完成后由 internal/app 统一检查）。
func (s *Service) MissingPorts() []string {
	var out []string
	for _, p := range []struct {
		name string
		ok   bool
	}{
		{"PaidHook", s.hook != nil},
		{"PurchaseLimits", s.limits != nil},
		{"OrderSourceRules", s.sourceRules != nil},
		{"FeatureSwitches", s.switches != nil},
		{"PendingNotifier", s.pending != nil},
		{"Alerter", s.alerts != nil},
		{"CommissionRefunds", s.refunds != nil},
		{"NodeRefundNotifier", s.nodeRefund != nil},
		{"WebhookEvents", s.events != nil},
		{"Realtime", s.rt != nil},
	} {
		if !p.ok {
			out = append(out, p.name)
		}
	}
	return out
}
