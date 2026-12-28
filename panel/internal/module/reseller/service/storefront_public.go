package service

// 分销商分站（00262）的客户一侧，免登录：分站首页、续费前查订阅、下单、付款、查单。
// 分站按编号（分销专用订阅域名上的 /shop?s=<编号>）或已核实的店铺域名（ctx 里的 ShopBinding）找到；
// 发布开关对这位分销商关着、分站没开、分销商不在 active 时一律当不存在。
// 客户查单的凭据是 HMAC(订单 id)，库里不存；凭据能看到订阅链接，所以不进任何地址（付款回跳只带订单 id）。

import (
	"context"
	"crypto/hmac"
	"encoding/hex"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/module/reseller/model"
	"github.com/aegispanel/aegis/internal/module/reseller/repo"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

var (
	errStorefrontMissing = errs.Newf(errs.NotFound, "这个分站不存在或已关闭")
	errShopSubMissing    = errs.Newf(errs.NotFound, "没找到这份订阅，请检查链接是否完整")
	errShopOrderMissing  = errs.Newf(errs.NotFound, "没找到这张订单")
)

// ShopPrice 是分站上的一档价（Amount 是分销商定的售价）。
type ShopPrice struct {
	PriceID      uuid.UUID
	Interval     string
	Count        int
	ValidityDays *int
	Amount       decimal.Decimal
}

// ShopPlan 是分站上的一个套餐。
type ShopPlan struct {
	PlanID       uuid.UUID
	Name, Kind   string
	TrafficBytes *int64
	DeviceLimit  *int
	Prices       []ShopPrice
}

// ShopPage 是分站首页的内容。
type ShopPage struct {
	Code, Title, Tagline, Intro string
	TelegramURL, TelegramLabel  string
	Plans                       []ShopPlan
}

// ShopRenewal 是续费前查到的那份订阅：这份订阅的套餐在本分站标了价的续费档。
type ShopRenewal struct {
	PlanName          string
	ExpiresAt         *time.Time
	ActivationPending bool
	Renewable         bool
	Prices            []ShopPrice
}

// ShopPlaced 是刚下的一张分站单与它的查单凭据。
type ShopPlaced struct {
	Order ordersvc.ShopOrder
	Token string
}

// ShopOrderStatus 是客户查单看到的样子；已开通时带上订阅。
type ShopOrderStatus struct {
	Order        ordersvc.ShopOrder
	Subscription *subsvc.GiftCardView
}

// openStorefront 找到 code 对应的分站（店铺域名上按绑定的分销商找，code 可省；给了就要对得上），
// 要求开关对他开着、分站开着、分销商 active。
func (s *Service) openStorefront(ctx context.Context, code string) (model.Reseller, repo.Storefront, error) {
	var (
		row repo.Storefront
		ok  bool
		err error
	)
	if shop, bound := ctx.Value(shopOwnerKey{}).(ShopBinding); bound {
		row, ok, err = s.repo.Storefront(ctx, shop.Owner)
		ok = ok && (code == "" || code == row.Code)
	} else {
		if !storefrontCodeOK(code) {
			return model.Reseller{}, repo.Storefront{}, errStorefrontMissing
		}
		row, ok, err = s.repo.StorefrontByCode(ctx, code)
	}
	if err != nil {
		return model.Reseller{}, repo.Storefront{}, err
	}
	if !ok || !row.Enabled || !s.storefrontReleased(ctx, row.Owner) {
		return model.Reseller{}, repo.Storefront{}, errStorefrontMissing
	}
	m, ok, err := s.repo.Reseller(ctx, row.Owner, false)
	if err != nil {
		return model.Reseller{}, repo.Storefront{}, err
	}
	if !ok || m.Status != StatusActive {
		return model.Reseller{}, repo.Storefront{}, errStorefrontMissing
	}
	return m, row, nil
}

func storefrontCodeOK(code string) bool {
	if len(code) != storefrontCodeLen {
		return false
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// shopOffers 是主站此刻卖给 m 的 use 档里、分站标了价且售价不低于拿货价的部分（低于的这一档暂时不列，免得客户下单才被拒）。
func (s *Service) shopOffers(ctx context.Context, m model.Reseller, use catalogsvc.Use) ([]ShopPlan, error) {
	cfg, err := s.settings.ResellerSettings(ctx)
	if err != nil {
		return nil, err
	}
	discount := discountOf(m, cfg)
	prices, err := s.repo.StorefrontPrices(ctx, m.UserID)
	if err != nil {
		return nil, err
	}
	amounts := make(map[uuid.UUID]decimal.Decimal, len(prices))
	for _, p := range prices {
		amounts[p.PriceID] = p.Amount
	}
	owner := m.UserID
	offers, err := s.plans.ListOffers(ctx, catalogsvc.OfferRequest{Use: use, UserID: &owner})
	if err != nil {
		return nil, err
	}
	out := []ShopPlan{}
	for _, op := range offers {
		plan := ShopPlan{
			PlanID: op.Plan.ID, Name: op.Plan.Name, Kind: op.Plan.Kind,
			TrafficBytes: op.Version.TrafficLimit(), DeviceLimit: op.Version.MaxDevices,
		}
		for _, p := range op.Prices {
			a, ok := amounts[p.ID]
			if !ok || a.LessThan(ordersvc.ShopCost(p.UnitAmount, discount)) {
				continue
			}
			plan.Prices = append(plan.Prices, ShopPrice{
				PriceID: p.ID, Interval: p.BillingInterval, Count: p.IntervalCount, ValidityDays: p.ValidityDays, Amount: a,
			})
		}
		if len(plan.Prices) > 0 {
			out = append(out, plan)
		}
	}
	return out, nil
}

// ShopPage 是分站首页：分站名（没填用品牌名，再没有用「订阅商店」）、品牌简介、TG 群与能新买的套餐。
func (s *Service) ShopPage(ctx context.Context, code string) (ShopPage, error) {
	m, row, err := s.openStorefront(ctx, code)
	if err != nil {
		return ShopPage{}, err
	}
	plans, err := s.shopOffers(ctx, m, catalogsvc.UseNew)
	if err != nil {
		return ShopPage{}, err
	}
	title := row.Title
	if title == "" {
		title = m.BrandName
	}
	if title == "" {
		title = "订阅商店"
	}
	return ShopPage{
		Code: row.Code, Title: title, Tagline: m.Tagline, Intro: m.Intro,
		TelegramURL: m.TelegramURL, TelegramLabel: m.TelegramLabel, Plans: plans,
	}, nil
}

// shopSubscription 按订阅链接找到这位分销商名下的一份订阅（认不出、不是他的回 errShopSubMissing）。
func (s *Service) shopSubscription(ctx context.Context, owner uuid.UUID, link string) (uuid.UUID, error) {
	if link == "" || len(link) > 2048 {
		return uuid.Nil, errShopSubMissing
	}
	ids, err := s.subs.ResellerResolveLinks(ctx, owner, []string{link})
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) && e.Code == errs.ValidationFailed {
			return uuid.Nil, errShopSubMissing
		}
		return uuid.Nil, err
	}
	id, ok := ids[link]
	if !ok || id == uuid.Nil {
		return uuid.Nil, errShopSubMissing
	}
	return id, nil
}

// ShopRenewLookup 是续费前查订阅：套餐名、到期时刻与这个套餐在本分站标了价的续费档。
func (s *Service) ShopRenewLookup(ctx context.Context, code, link string) (ShopRenewal, error) {
	m, _, err := s.openStorefront(ctx, code)
	if err != nil {
		return ShopRenewal{}, err
	}
	id, err := s.shopSubscription(ctx, m.UserID, link)
	if err != nil {
		return ShopRenewal{}, err
	}
	v, err := s.subs.GiftCardView(ctx, id, m.UserID)
	if errors.Is(err, subsvc.ErrNotFound) {
		return ShopRenewal{}, errShopSubMissing
	}
	if err != nil {
		return ShopRenewal{}, err
	}
	out := ShopRenewal{PlanName: v.PlanName, ActivationPending: v.State == "pending", Prices: []ShopPrice{}}
	if !v.Permanent && !out.ActivationPending {
		t := v.PeriodEnd
		out.ExpiresAt = &t
	}
	plans, err := s.shopOffers(ctx, m, catalogsvc.UseRenewal)
	if err != nil {
		return ShopRenewal{}, err
	}
	for _, p := range plans {
		if p.PlanID == v.PlanID && p.Kind == catalogsvc.KindSubscription {
			out.Prices, out.Renewable = p.Prices, true
		}
	}
	return out, nil
}

// ShopPlace 在分站下一张单：link 非空是给这份订阅续费，否则新买 priceID 这一档。
// 先锁分销商行（与暂停、改分站售价串行），在同一个事务里读售价、建单。
func (s *Service) ShopPlace(ctx context.Context, code string, priceID uuid.UUID, link string, origin ordersvc.RequestOrigin) (ShopPlaced, error) {
	m, _, err := s.openStorefront(ctx, code)
	if err != nil {
		return ShopPlaced{}, err
	}
	owner := m.UserID
	in := ordersvc.ShopCheckout{Owner: owner, PriceID: priceID, Origin: origin}
	if link != "" {
		id, err := s.shopSubscription(ctx, owner, link)
		if err != nil {
			return ShopPlaced{}, err
		}
		in.SubscriptionID = &id
	} else {
		plans, err := s.shopOffers(ctx, m, catalogsvc.UseNew)
		if err != nil {
			return ShopPlaced{}, err
		}
		for _, p := range plans {
			for _, pr := range p.Prices {
				if pr.PriceID == priceID {
					in.PlanID = p.PlanID
				}
			}
		}
		if in.PlanID == uuid.Nil {
			return ShopPlaced{}, ordersvc.ErrShopPriceBelowCost
		}
	}
	var out ShopPlaced
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		locked, err := s.lockActive(ctx, owner)
		if err != nil {
			return errStorefrontMissing
		}
		// 锁住分销商之后重读：分销总开关关着时同分销中心开、续一样不卖；分站在等锁期间被关掉的也不卖
		cfg, err := s.settings.ResellerSettings(ctx)
		if err != nil {
			return err
		}
		if !cfg.Enabled {
			return errDisabled
		}
		if row, ok, err := s.repo.Storefront(ctx, owner); err != nil {
			return err
		} else if !ok || !row.Enabled {
			return errStorefrontMissing
		}
		prices, err := s.repo.StorefrontPrices(ctx, owner)
		if err != nil {
			return err
		}
		var amount decimal.Decimal
		for _, p := range prices {
			if p.PriceID == priceID {
				amount = p.Amount
			}
		}
		if !amount.IsPositive() {
			return ordersvc.ErrShopPriceBelowCost
		}
		in.Amount, in.DiscountBP = amount, discountOf(locked, cfg)
		o, err := s.orders.PlaceShopOrder(ctx, in)
		if err != nil {
			return err
		}
		out = ShopPlaced{Order: o, Token: s.shopToken(o.OrderID)}
		return nil
	})
	return out, err
}

// shopToken 是一张分站单的查单凭据（64 位十六进制）。
func (s *Service) shopToken(orderID uuid.UUID) string {
	return hex.EncodeToString(s.keys.HMAC(crypto.InfoHMACResellerStorefront, orderID[:]))
}

// checkShopToken 核对查单凭据（常数时间）。
func (s *Service) checkShopToken(orderID uuid.UUID, token string) error {
	got, err := hex.DecodeString(token)
	if err != nil || !hmac.Equal(got, s.keys.HMAC(crypto.InfoHMACResellerStorefront, orderID[:])) {
		return errShopOrderMissing
	}
	return nil
}

// ShopPay 为一张分站单发起支付。回跳地址由这里按分站地址拼：<分站地址>#order=<id>，不带凭据（会经过支付渠道）。
func (s *Service) ShopPay(ctx context.Context, code string, orderID uuid.UUID, token, provider, method string) (paymentsvc.IntentResult, error) {
	if err := s.checkShopToken(orderID, token); err != nil {
		return paymentsvc.IntentResult{}, err
	}
	m, row, err := s.openStorefront(ctx, code)
	if err != nil {
		return paymentsvc.IntentResult{}, err
	}
	url, err := s.storefrontURL(ctx, row)
	if err != nil {
		return paymentsvc.IntentResult{}, err
	}
	if url == "" {
		return paymentsvc.IntentResult{}, errStorefrontMissing
	}
	res, err := s.orders.PayShop(ctx, m.UserID, ordersvc.PayInput{
		OrderID: orderID, Provider: provider, Method: method, ReturnURL: url + "#order=" + orderID.String(),
	})
	if errors.Is(err, ordersvc.ErrNotFound) {
		return paymentsvc.IntentResult{}, errShopOrderMissing
	}
	return res, err
}

// ShopOrderStatus 是客户查单：refresh 为真先向渠道查一次单（「我已付款」）。已开通时带上订阅链接。
// 分站关了照样能查已下的单（客户付过钱要能拿到订阅），只要分销商还在、凭据对得上。
func (s *Service) ShopOrderStatus(ctx context.Context, code string, orderID uuid.UUID, token string, refresh bool) (ShopOrderStatus, error) {
	if err := s.checkShopToken(orderID, token); err != nil {
		return ShopOrderStatus{}, err
	}
	owner, err := s.shopOwnerForOrder(ctx, code)
	if err != nil {
		return ShopOrderStatus{}, err
	}
	var o ordersvc.ShopOrder
	if refresh {
		o, err = s.orders.QueryShop(ctx, orderID, owner)
	} else {
		o, err = s.orders.ShopOrder(ctx, orderID, owner)
	}
	if errors.Is(err, ordersvc.ErrNotFound) {
		return ShopOrderStatus{}, errShopOrderMissing
	}
	if err != nil {
		return ShopOrderStatus{}, err
	}
	out := ShopOrderStatus{Order: o}
	if o.Status == ordersvc.StatusFulfilled && o.SubscriptionID != nil {
		v, err := s.subs.GiftCardView(ctx, *o.SubscriptionID, owner)
		if err != nil && !errors.Is(err, subsvc.ErrNotFound) {
			return ShopOrderStatus{}, err
		}
		if err == nil {
			// 续费单只回续上的结果、不回链接：付款的人拿着的是旧链接，分销商因泄露换了链接后，旧续费单的凭据不能再拿到新链接
			if o.Kind == ordersvc.KindRenewal {
				v.Link = ""
			}
			out.Subscription = &v
		}
	}
	return out, nil
}

// shopOwnerForOrder 是查单时的分站主人：只要分站存在（开关、开没开、分销商状态都不看），店铺域名上按绑定找。
func (s *Service) shopOwnerForOrder(ctx context.Context, code string) (uuid.UUID, error) {
	var (
		row repo.Storefront
		ok  bool
		err error
	)
	if shop, bound := ctx.Value(shopOwnerKey{}).(ShopBinding); bound {
		row, ok, err = s.repo.Storefront(ctx, shop.Owner)
		ok = ok && (code == "" || code == row.Code)
	} else if storefrontCodeOK(code) {
		row, ok, err = s.repo.StorefrontByCode(ctx, code)
	}
	if err != nil {
		return uuid.Nil, err
	}
	if !ok {
		return uuid.Nil, errShopOrderMissing
	}
	return row.Owner, nil
}
