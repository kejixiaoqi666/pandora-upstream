// Package service 是 reseller 模块的业务层：分销申请与人工审核、分销商（暂停、恢复、品牌名、备注）、
// 分销中心（批量开、批量续、销毁退款、换链接、列表与导出）。
//
// 本模块只记「谁是分销商」：订阅归 subscription、订单与退款归 order、余额归 ledger、设置归 settings，都经端口调属主 service。
// 分销中心的写入口只给 active 的分销商；暂停的只能看（已卖出的订阅照常能用）；总开关关着时不收申请、不开不续。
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
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 分销商与申请的状态（库里 CHECK）。
const (
	StatusActive    = "active"
	StatusSuspended = "suspended"

	AppPending  = "pending"
	AppApproved = "approved"
	AppRejected = "rejected"
)

// 审计动作。
const (
	ActionApplied            = "reseller.applied"
	ActionApproved           = "reseller.approved"
	ActionRejected           = "reseller.rejected"
	ActionStatusChanged      = "reseller.status_changed"
	ActionNoteChanged        = "reseller.note_changed"
	ActionBrandChanged       = "reseller.brand_changed"
	ActionTelegramChanged    = "reseller.telegram_changed"
	ActionRenewURLChanged    = "reseller.renew_url_changed"
	ActionCustomLinesChanged = "reseller.custom_lines_changed"
	ActionDiscountChanged    = "reseller.discount_changed"
	ActionDailyLimitChanged  = "reseller.daily_limit_changed"
	resourceUser             = "user"
	resourceApplication      = "reseller_application"
)

var (
	errDisabled      = errs.Newf(errs.Forbidden, "分销暂未开放")
	errNotReseller   = errs.Newf(errs.Forbidden, "你还不是分销商，先提交申请")
	errSuspended     = errs.Newf(errs.Forbidden, "你的分销资格已暂停，请联系客服")
	errAlreadyIn     = errs.Newf(errs.Conflict, "你已经是分销商了")
	errPendingExists = errs.Newf(errs.Conflict, "你的申请还在审核中，请耐心等待")
	errNotPending    = errs.Newf(errs.Conflict, "这条申请已经审核过了")
)

// txRunner 是 *tx.Manager 的事务入口。
type txRunner interface {
	Do(ctx context.Context, fn func(ctx context.Context) error) error
}

// auditWriter 是 audit service 的写入面。
type auditWriter interface {
	Write(ctx context.Context, e auditsvc.Event) error
}

// Settings 是 reseller 要的设置读取面；*settingssvc.Service 直接满足。
type Settings interface {
	ResellerSettings(ctx context.Context) (settingssvc.ResellerSettings, error)
	Site(ctx context.Context) (settingssvc.Site, error)
	// SwitchEnabledFor 带分销商账号读发布开关（礼品卡的 release.reseller.gift_cards；全站关着时名单里的账号照样能开卡）
	SwitchEnabledFor(ctx context.Context, code string, userID uuid.UUID) (bool, error)
}

// Users 是 reseller 要的账号读取面；*identitysvc.Service 直接满足。
type Users interface {
	Emails(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error)
	IsDeleted(ctx context.Context, id uuid.UUID) (bool, error)
	// 挂靠账号：Prepare 在事务外定邮箱、算口令哈希，Insert 在事务里建账号与邀请关系
	PrepareResellerAccounts(ctx context.Context, resellerID uuid.UUID, n int) ([]identitysvc.PreparedAccount, error)
	InsertResellerAccounts(ctx context.Context, resellerID uuid.UUID, prepared []identitysvc.PreparedAccount) ([]identitysvc.ResellerAccount, error)
	// 分销商管挂靠账号：看状态与口令、改口令、到期注销、老账号换随机口令
	ResellerAccountInfos(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]identitysvc.ResellerAccountInfo, error)
	SetResellerAccountPassword(ctx context.Context, resellerID, accountID uuid.UUID, password string) (string, error)
	ResetDefaultResellerPassword(ctx context.Context, resellerID, accountID uuid.UUID) (bool, error)
	PurgeResellerAccount(ctx context.Context, accountID uuid.UUID, reason string) (bool, error)
}

// Orders 是分销单的入口；*ordersvc.Service 直接满足。
type Orders interface {
	GiftQuote(ctx context.Context, owner, planID, priceID uuid.UUID, discountBP int, current bool) (ordersvc.GiftQuote, error)
	OpenResellerBatch(ctx context.Context, in ordersvc.ResellerBatch) (ordersvc.ResellerOpened, error)
	RenewResellerBatch(ctx context.Context, in ordersvc.ResellerRenewals) (ordersvc.ResellerRenewed, error)
	QuoteResellerRenewal(ctx context.Context, in ordersvc.ResellerRenewals) (ordersvc.ResellerRenewalQuote, error)
	DestroyReseller(ctx context.Context, userID, subID uuid.UUID, actor ordersvc.Actor) (decimal.Decimal, error)
	PreviewResellerDestroy(ctx context.Context, userID, subID uuid.UUID) (ordersvc.ResellerDestroyPreview, error)
	ResellerDaily(ctx context.Context, userID uuid.UUID, since time.Time, tz string) ([]ordersvc.ResellerDay, error)
	ResellerTotals(ctx context.Context, userIDs []uuid.UUID, since time.Time) ([]ordersvc.ResellerTotal, error)
	PlaceShopOrder(ctx context.Context, in ordersvc.ShopCheckout) (ordersvc.ShopOrder, error)
	ShopOrder(ctx context.Context, orderID, owner uuid.UUID) (ordersvc.ShopOrder, error)
	PayShop(ctx context.Context, owner uuid.UUID, in ordersvc.PayInput) (paymentsvc.IntentResult, error)
	QueryShop(ctx context.Context, orderID, owner uuid.UUID) (ordersvc.ShopOrder, error)
	ShopOrders(ctx context.Context, owner uuid.UUID, limit int) ([]ordersvc.ShopOrder, error)
}

// Subscriptions 是分销中心要的订阅读写面；*subsvc.Service 直接满足。
type Subscriptions interface {
	ResellerReady(ctx context.Context) error
	ResellerUsage(context.Context, uuid.UUID, uuid.UUID) (subsvc.UsageDigest, error)
	ResellerPlanChoices(context.Context, uuid.UUID) ([]subsvc.ResellerChoice, error)
	ResellerSubscriptions(ctx context.Context, owner uuid.UUID, f subsvc.ResellerFilter) (subsvc.ResellerPage, error)
	ResellerCountsOf(ctx context.Context, owner uuid.UUID) (subsvc.ResellerCounts, error)
	ResellerResolveLinks(ctx context.Context, owner uuid.UUID, links []string) (map[string]uuid.UUID, error)
	ResellerRotate(ctx context.Context, id, owner uuid.UUID, actor subsvc.Actor) (string, error)
	ResellerPause(ctx context.Context, id, owner uuid.UUID) error
	ResellerResume(ctx context.Context, id, owner uuid.UUID) error
	ResellerUnlinked(ctx context.Context, owner uuid.UUID, only []uuid.UUID, limit int) ([]uuid.UUID, error)
	ResellerLinkAccount(ctx context.Context, owner, subID, accountID uuid.UUID) (bool, error)
	ResellerAccountOf(ctx context.Context, owner, subID uuid.UUID) (uuid.UUID, bool, error)
	ResellerFetchDetail(ctx context.Context, owner, subID uuid.UUID) ([]subsvc.ResellerFetch, int, error)
	ResellerExpiredAccounts(ctx context.Context, before time.Time, after *subsvc.ResellerExpiredRow, limit int) ([]subsvc.ResellerExpiredRow, error)
	ResellerCloseExpired(ctx context.Context, id, owner uuid.UUID) (bool, error)
	ResellerRedeemURL(ctx context.Context) (string, error)
	GiftCardView(ctx context.Context, id, owner uuid.UUID) (subsvc.GiftCardView, error)
}

// Plans 是套餐名的读取面；*catalogsvc.Service 直接满足。
type Plans interface {
	PlansByIDs(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]catalogsvc.Plan, error)
	ListOffers(ctx context.Context, req catalogsvc.OfferRequest) ([]catalogsvc.OfferPlan, error)
}

// Hasher 是礼品卡卡密的查找 HMAC；*crypto.Keys 直接满足。
type Hasher interface {
	HMAC(info string, data []byte) []byte
}

// Sealer 封存与打开卡密的明文；*crypto.Sealer 直接满足。
type Sealer interface {
	Seal(plain, aad []byte) ([]byte, error)
	Open(sealed, aad []byte) ([]byte, error)
}

// Idempotency 是幂等认领的完成入口；*idemsvc.Service 直接满足。
type Idempotency interface {
	Complete(ctx context.Context, c *idemsvc.Claim, r idemsvc.Response) error
}

// Balances 是余额读取面；*ledgersvc.Service 直接满足。
type Balances interface {
	Balance(ctx context.Context, userID uuid.UUID) (decimal.Decimal, error)
}

// Service 是 reseller 模块对外的业务入口。
type Service struct {
	platformHosts func(context.Context) ([]string, error)
	probeShop     func(context.Context, ShopDomain) (bool, time.Time)
	repo          *repo.Repo
	tx            txRunner
	audit         auditWriter
	settings      Settings
	users         Users
	orders        Orders
	subs          Subscriptions
	balances      Balances
	idem          Idempotency
	sessions      Sessions
	plans         Plans
	keys          Hasher
	sealer        Sealer
	now           func() time.Time
}

// Deps 是 reseller service 依赖的各模块 service（都在 app 里装配；*xxxsvc.Service 直接满足各自的接口）。
type Deps struct {
	PlatformHosts func(context.Context) ([]string, error)
	Settings      Settings
	Users         Users
	Orders        Orders
	Subs          Subscriptions
	Balances      Balances
	Idem          Idempotency
	Plans         Plans
	Keys          Hasher
	Sealer        Sealer
}

// New 构造 reseller service。
func New(r *repo.Repo, txm txRunner, audit auditWriter, d Deps) *Service {
	return &Service{
		platformHosts: d.PlatformHosts, probeShop: probeShop,
		repo: r, tx: txm, audit: audit, settings: d.Settings, users: d.Users, orders: d.Orders, subs: d.Subs,
		balances: d.Balances, idem: d.Idem, plans: d.Plans, keys: d.Keys, sealer: d.Sealer, now: time.Now,
	}
}

// clock 是截到微秒的 UTC 当前时刻（与库里 timestamptz 同精度）。
func (s *Service) clock() time.Time { return s.now().UTC().Truncate(time.Microsecond) }

// principal 取登录主体。
func principal(ctx context.Context) (authn.Principal, error) {
	p, ok := authn.From(ctx)
	if !ok || p.UserID == uuid.Nil {
		return authn.Principal{}, errs.New(errs.Unauthorized)
	}
	return p, nil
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

// writeAudit 写一条审计。
func (s *Service) writeAudit(ctx context.Context, action, resourceType string, id uuid.UUID, data map[string]any) error {
	rid := id
	return s.audit.Write(ctx, auditsvc.Event{Action: action, ResourceType: resourceType, ResourceID: &rid, Data: data})
}

// Brand 是分销订阅拉取时要的分销商设置（subscription 的 ResellerBrands 端口）：品牌名是 App 里的配置名，
// 自定义线路是订阅里多出的占位节点。不是分销商回零值；已暂停的不给自定义线路（后台暂停即撤下），品牌名照给。
func (s *Service) Brand(ctx context.Context, userID uuid.UUID) (subsvc.ResellerBrand, error) {
	m, ok, err := s.repo.Reseller(ctx, userID, false)
	if err != nil || !ok {
		return subsvc.ResellerBrand{}, err
	}
	out := subsvc.ResellerBrand{Name: m.BrandName}
	if m.Status == StatusActive {
		out.CustomLines = m.CustomLines
	}
	return out, nil
}

// ImportBrand 是分销导入页上分销商自己填的内容（subscription 的 ResellerBrands 端口）：TG 群链接（「一键加入 TG 群」）、
// 续费链接（「去续费」）、品牌简介与介绍。不是分销商、已暂停回零值（暂停的分销商不再在公开导入页上露这些内容）。
func (s *Service) ImportBrand(ctx context.Context, userID uuid.UUID) (subsvc.ResellerImportBrand, error) {
	m, ok, err := s.repo.Reseller(ctx, userID, false)
	if err != nil || !ok || m.Status != StatusActive {
		return subsvc.ResellerImportBrand{}, err
	}
	return subsvc.ResellerImportBrand{TelegramURL: m.TelegramURL, TelegramLabel: m.TelegramLabel, RenewURL: m.RenewURL, Tagline: m.Tagline, Intro: m.Intro}, nil
}

// dayStart 是站点时区的今天零点（每日开通上限从这里数）；时区无效时按 UTC。
func (s *Service) dayStart(ctx context.Context, now time.Time) (time.Time, error) {
	site, err := s.settings.Site(ctx)
	if err != nil {
		return time.Time{}, err
	}
	loc, err := time.LoadLocation(site.Timezone)
	if err != nil || site.Timezone == "" {
		loc = time.UTC
	}
	t := now.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc).UTC(), nil
}
