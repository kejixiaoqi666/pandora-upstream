package service

// 分销商分站的订单（00262）：客户在分站上按分销商定的售价下单，单子记在分销商名下（channel = shop），应付全部走渠道付款，
// 不碰他的余额、不过用户端购买限制、不收券；付款结算后开出（或续上）一份分销订阅，利润（小计 − 下单时的拿货价）
// 经 PaidHook 交 commission 记成他的分站收益。拿货价与分销中心自己开、续同一个 resellerPrice。
// 归属与发布开关、分站售价、客户的查单凭据由 reseller 模块管；这里只认「这张单是 owner 名下的分站单」。

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	"github.com/aegispanel/aegis/internal/module/order/repo"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ErrShopPriceBelowCost 是分站售价低于此刻的拿货价（主站调了价或分销商的折扣变了）：这一档暂时不卖。
var ErrShopPriceBelowCost = errs.Newf(errs.Conflict, "这个套餐暂时不能买了，请刷新页面")

// shopPricing 把零售价档换成分站单的价：单价是分站售价，拿货价 = resellerPrice(零售价, 折扣)；售价低于拿货价回 ErrShopPriceBelowCost。
func shopPricing(list catalogsvc.Price, amount decimal.Decimal, discountBP int) (catalogsvc.Price, *decimal.Decimal, error) {
	cost := resellerPrice(list.UnitAmount, discountBP)
	if !amount.IsPositive() || amount.LessThan(cost) {
		return catalogsvc.Price{}, nil, ErrShopPriceBelowCost
	}
	list.UnitAmount = amount
	return list, &cost, nil
}

// ShopCost 是一档价现在给 owner 的拿货价（分站价格表显示用，只读）。
func ShopCost(list decimal.Decimal, discountBP int) decimal.Decimal {
	return resellerPrice(list, discountBP)
}

// ShopCheckout 是分站上的一张单。SubscriptionID 为 nil 是新买（PlanID、PriceID 必填），否则给 owner 名下这份分销订阅续 PriceID 这一档。
type ShopCheckout struct {
	Owner          uuid.UUID
	PlanID         uuid.UUID
	PriceID        uuid.UUID
	SubscriptionID *uuid.UUID
	// Amount 是分站售价；DiscountBP 是分销商此刻的生效折扣（reseller 读设置传入）
	Amount     decimal.Decimal
	DiscountBP int
	Origin     RequestOrigin
}

// ShopOrder 是一张分站单给客户与分销商看的样子。
type ShopOrder struct {
	OrderID        uuid.UUID
	OrderNo        string
	Kind           string
	Status         string
	PlanName       string
	Amount         decimal.Decimal
	Profit         decimal.Decimal
	ExpiresAt      time.Time
	CreatedAt      time.Time
	PaidAt         *time.Time
	SubscriptionID *uuid.UUID
}

// PlaceShopOrder 在 ctx 的事务里（没有就自己开）建一张待付的分站单。新买锁套餐行（与删套餐互斥）；续费先锁 owner 名下的这份分销订阅，
// 能不能续与分销中心续费同一个 priceRenewal（停用、关窗、挂着未完的单、一次性套餐都回原话）。
func (s *Service) PlaceShopOrder(ctx context.Context, in ShopCheckout) (ShopOrder, error) {
	var out ShopOrder
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.rejectDeleted(ctx, in.Owner); err != nil {
			return err
		}
		actor := Actor{Kind: ActorSystem}
		checkout := Checkout{Origin: in.Origin}
		var o model.Order
		if in.SubscriptionID != nil {
			sub, err := s.subs.LockReseller(ctx, *in.SubscriptionID, in.Owner)
			if err != nil {
				return err
			}
			priceID := in.PriceID
			amount := in.Amount
			if _, o, err = s.placeRenewal(ctx, renewalDraft{
				Sub: sub, PriceID: &priceID, UserID: in.Owner, Checkout: checkout, Actor: actor,
				DiscountBP: in.DiscountBP, ShopAmount: &amount,
			}); err != nil {
				return err
			}
		} else {
			owner := in.Owner
			offer, err := s.catalog.Offer(ctx, in.PriceID, catalogsvc.OfferRequest{
				Use: catalogsvc.UseNew, UserID: &owner, PlanID: &in.PlanID, Lock: true, Now: s.clock(),
			})
			if err != nil {
				return err
			}
			price, cost, err := shopPricing(offer.Price, in.Amount, in.DiscountBP)
			if err != nil {
				return err
			}
			item, err := newOrderItemFromOffer(offer, price)
			if err != nil {
				return err
			}
			if _, o, err = s.place(ctx, draft{
				Kind: KindNew, UserID: in.Owner, Subtotal: price.UnitAmount, CouponPlanID: &in.PlanID,
				Item: item, Checkout: checkout, Actor: actor, ShopCost: cost,
			}); err != nil {
				return err
			}
		}
		views, err := s.shopViews(ctx, []model.Order{o})
		if err != nil {
			return err
		}
		out = views[0]
		return nil
	})
	return out, err
}

// shopOrder 读 owner 名下的一张分站单。
func (s *Service) shopOrder(ctx context.Context, orderID, owner uuid.UUID, lock repo.Lock) (model.Order, bool, error) {
	o, ok, err := s.repo.OrderByID(ctx, orderID, lock)
	if err != nil || !ok {
		return model.Order{}, false, err
	}
	if o.UserID != owner || o.Channel != ChannelShop {
		return model.Order{}, false, nil
	}
	return o, true, nil
}

// ShopOrder 读 owner 名下的一张分站单（只读）。
func (s *Service) ShopOrder(ctx context.Context, orderID, owner uuid.UUID) (ShopOrder, error) {
	o, ok, err := s.shopOrder(ctx, orderID, owner, repo.NoLock)
	if err != nil {
		return ShopOrder{}, err
	}
	if !ok {
		return ShopOrder{}, ErrNotFound
	}
	views, err := s.shopViews(ctx, []model.Order{o})
	if err != nil {
		return ShopOrder{}, err
	}
	return views[0], nil
}

// PayShop 为 owner 名下的一张分站单发起支付（客户免登录）：锁单、核对与用户端 Pay 同一套，回跳地址由 reseller 按分站地址拼好。
func (s *Service) PayShop(ctx context.Context, owner uuid.UUID, in PayInput) (paymentsvc.IntentResult, error) {
	return s.pay(ctx, in, func(ctx context.Context, lock repo.Lock) (model.Order, bool, error) {
		return s.shopOrder(ctx, in.OrderID, owner, lock)
	}, true)
}

// QueryShop 是分站上「我已付款」：向渠道查一次单（查到已付就补记），再回这张单的最新状态。payment.Query 在事务外调。
func (s *Service) QueryShop(ctx context.Context, orderID, owner uuid.UUID) (ShopOrder, error) {
	o, ok, err := s.shopOrder(ctx, orderID, owner, repo.NoLock)
	if err != nil {
		return ShopOrder{}, err
	}
	if !ok {
		return ShopOrder{}, ErrNotFound
	}
	if o.Status == StatusPending {
		if _, err := s.query(ctx, orderID); err != nil {
			return ShopOrder{}, err
		}
	}
	return s.ShopOrder(ctx, orderID, owner)
}

// ShopOrders 是 owner 最近的分站单（新的在前，最多 limit 张，只读）。
func (s *Service) ShopOrders(ctx context.Context, owner uuid.UUID, limit int) ([]ShopOrder, error) {
	rows, err := s.repo.ShopOrders(ctx, owner, limit)
	if err != nil {
		return nil, err
	}
	return s.shopViews(ctx, rows)
}

// shopViews 一页分站单拼上套餐名（订单行快照名，一条查询）。
func (s *Service) shopViews(ctx context.Context, rows []model.Order) ([]ShopOrder, error) {
	ids := make([]uuid.UUID, len(rows))
	for i, o := range rows {
		ids[i] = o.ID
	}
	items, err := s.repo.ItemsByOrders(ctx, ids)
	if err != nil {
		return nil, err
	}
	names := make(map[uuid.UUID]string, len(items))
	for _, it := range items {
		names[it.OrderID] = it.SnapshotName
	}
	out := make([]ShopOrder, len(rows))
	for i, o := range rows {
		profit := decimal.Zero
		if p := shopProfit(o); p != nil {
			profit = *p
		}
		out[i] = ShopOrder{
			OrderID: o.ID, OrderNo: o.OrderNo, Kind: o.Kind, Status: o.Status, PlanName: names[o.ID],
			Amount: o.TotalAmount, Profit: profit, ExpiresAt: o.ExpiresAt, CreatedAt: o.CreatedAt,
			PaidAt: o.PaidAt, SubscriptionID: o.SubscriptionID,
		}
	}
	return out, nil
}
