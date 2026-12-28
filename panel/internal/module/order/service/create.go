package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/money"
)

// hasNUL 判断字符串是否含 NUL（PG 文本列存不了）。
func hasNUL(s string) bool {
	return strings.ContainsRune(s, 0)
}

// rejectNUL 含 NUL 时回 422，字段名对应请求 JSON。
func rejectNUL(field, s string) error {
	if hasNUL(s) {
		return errs.Invalid(map[string]string{field: "不能包含非法字符"})
	}
	return nil
}

// snapshotJSON 把套餐版本权益与配额编成订单行快照 JSON。
func snapshotJSON(v catalogsvc.Version) (ents, quotas string, err error) {
	type entSnap struct {
		Code  string          `json:"code"`
		Value json.RawMessage `json:"value"`
	}
	entOut := make([]entSnap, 0, len(v.Entitlements))
	for _, e := range v.Entitlements {
		entOut = append(entOut, entSnap{Code: e.Code, Value: e.Value})
	}
	type quotaSnap struct {
		Metric string `json:"metric"`
		Limit  *int64 `json:"limit"`
		Unit   string `json:"unit"`
		Period string `json:"period"`
	}
	quotaOut := make([]quotaSnap, 0, len(v.Quotas))
	for _, q := range v.Quotas {
		quotaOut = append(quotaOut, quotaSnap{
			Metric: q.Metric,
			Limit:  q.Limit,
			Unit:   q.Unit,
			Period: q.Period,
		})
	}
	var eb, qb []byte
	eb, err = json.Marshal(entOut)
	if err != nil {
		return "", "", err
	}
	qb, err = json.Marshal(quotaOut)
	if err != nil {
		return "", "", err
	}
	return string(eb), string(qb), nil
}

// pendingNewOrderConflict 检查同一套餐的待付新购单。
func pendingNewOrderConflict(ctx context.Context, s *Service, userID, planID uuid.UUID, planName string, now time.Time) error {
	pending, ok, err := s.repo.PendingNewOrderForPlan(ctx, userID, planID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	lapsed := !pending.ExpiresAt.After(now)
	msg := "你有一张还没付款的「" + planName + "」订单，继续付款或取消后再买"
	if lapsed {
		msg = "你有一张已超过付款期限的「" + planName + "」订单，取消后再买"
	}
	e := errs.Newf(errs.OrderPending, msg)
	e.Fields = map[string]string{"order_id": pending.ID.String()}
	if lapsed {
		e.Fields["lapsed"] = "true"
	}
	return e
}

// validateNewCopyLabel 新购备注名校验：起了名不能与本人另一份重名；
// 另买一份且不起名时，本人同套餐还有没起名、未停用的一份就要求先起名。
func validateNewCopyLabel(in NewOrderInput, planName string, us subsvc.UserSubscriptions, now time.Time) error {
	label, err := subsvc.NormalizeLabel(in.Label)
	if err != nil {
		return err
	}
	if label != "" {
		for _, sum := range us.Subscriptions {
			if sum.Label != nil && strings.EqualFold(*sum.Label, label) {
				return errs.Invalid(map[string]string{"label": "这个名字已经用在另一份上了，换一个吧"})
			}
		}
		return nil
	}
	if !in.NewCopy {
		return nil
	}
	for _, sum := range us.Subscriptions {
		if sum.PlanID != in.PlanID {
			continue
		}
		if sum.Label != nil {
			continue
		}
		if sum.StateAt(now) != subsvc.StateEnded {
			return errs.Invalid(map[string]string{
				"label": "不起名的话，App 里会有两个「" + planName + "」，分不清哪个是哪个，先给它起个名字",
			})
		}
	}
	return nil
}

// newOrderItemFromOffer 用下单快照组新购的订单行（版本取套餐当前发布版本）。
func newOrderItemFromOffer(offer catalogsvc.Offer, price catalogsvc.Price) (*model.Item, error) {
	ents, quotas, err := snapshotJSON(offer.Version)
	if err != nil {
		return nil, err
	}
	ver := offer.Version.Version
	interval := price.BillingInterval
	ic := price.IntervalCount
	planID := offer.Plan.ID
	verID := offer.Version.ID
	priceID := price.ID
	return &model.Item{
		PriceID:               &priceID,
		PlanID:                &planID,
		PlanVersionID:         &verID,
		SnapshotName:          offer.Plan.Name,
		SnapshotPlanVersion:   &ver,
		SnapshotInterval:      &interval,
		SnapshotIntervalCount: &ic,
		SnapshotEntitlements:  ents,
		SnapshotQuotas:        quotas,
		Quantity:              1,
		UnitAmount:            price.UnitAmount,
		LineAmount:            price.UnitAmount,
	}, nil
}

// renewalOrderItem 组续费的订单行：版本用套餐当前版本（老用户下周期切到它），价格用这次选的价格档。
func renewalOrderItem(sub subsvc.Subscription, ver catalogsvc.Version, price catalogsvc.Price, planName string) (*model.Item, error) {
	ents, quotas, err := snapshotJSON(ver)
	if err != nil {
		return nil, err
	}
	vno := ver.Version
	interval := price.BillingInterval
	ic := price.IntervalCount
	planID := sub.PlanID
	verID := ver.ID
	priceID := price.ID
	return &model.Item{
		PriceID:               &priceID,
		PlanID:                &planID,
		PlanVersionID:         &verID,
		SnapshotName:          planName,
		SnapshotPlanVersion:   &vno,
		SnapshotInterval:      &interval,
		SnapshotIntervalCount: &ic,
		SnapshotEntitlements:  ents,
		SnapshotQuotas:        quotas,
		Quantity:              1,
		UnitAmount:            price.UnitAmount,
		LineAmount:            price.UnitAmount,
	}, nil
}

// CreateNewOrder 用户端新购。
func (s *Service) CreateNewOrder(ctx context.Context, in NewOrderInput) (Created, error) {
	userID, err := customerUser(ctx)
	if err != nil {
		return Created{}, err
	}
	p, err := principal(ctx)
	if err != nil {
		return Created{}, err
	}
	actor := actorFrom(p)
	if err := rejectNUL("coupon_code", in.CouponCode); err != nil {
		return Created{}, err
	}
	if err := rejectNUL("label", in.Label); err != nil {
		return Created{}, err
	}

	var created Created
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.rejectDeleted(ctx, userID); err != nil {
			return err
		}
		now := s.clock()
		label, err := subsvc.NormalizeLabel(in.Label)
		if err != nil {
			return err
		}
		uid := userID
		offer, err := s.catalog.Offer(ctx, in.PriceID, catalogsvc.OfferRequest{
			Use:    catalogsvc.UseNew,
			UserID: &uid,
			PlanID: &in.PlanID,
			Lock:   true,
			Now:    now,
		})
		if err != nil {
			return err
		}
		if !in.NewCopy {
			if _, ok, err := s.subs.RenewableForPlan(ctx, userID, in.PlanID, false); err != nil {
				return err
			} else if ok {
				if offer.Plan.Kind == catalogsvc.KindOneTime {
					return ErrSamePlanUseStack
				}
				return ErrSamePlanUseRenewal
			}
		}
		us, err := s.subs.ByUser(ctx, userID)
		if err != nil {
			return err
		}
		if err := validateNewCopyLabel(in, offer.Plan.Name, us, now); err != nil {
			return err
		}
		if err := pendingNewOrderConflict(ctx, s, userID, in.PlanID, offer.Plan.Name, now); err != nil {
			return err
		}
		item, err := newOrderItemFromOffer(offer, offer.Price)
		if err != nil {
			return err
		}
		var labelPtr *string
		if label != "" {
			labelPtr = &label
		}
		created, _, err = s.place(ctx, draft{
			Kind:         KindNew,
			UserID:       userID,
			Subtotal:     offer.Price.UnitAmount,
			CouponPlanID: &in.PlanID,
			Label:        labelPtr,
			Item:         item,
			Checkout:     in.Checkout,
			Actor:        actor,
			AuditAction:  ActionOrderCreated,
			AuditData: map[string]any{
				"plan_version": offer.Version.Version,
				"new_copy":     in.NewCopy,
			},
		})
		if err != nil {
			return err
		}
		return s.completeCreate(ctx, created.OrderID, func() (idemsvc.Response, error) {
			if in.Reply == nil {
				return idemsvc.Response{}, nil
			}
			return in.Reply(created)
		})
	})
	if err != nil {
		return Created{}, err
	}
	return created, nil
}

// CreateRenewalOrder 用户端续费。
func (s *Service) CreateRenewalOrder(ctx context.Context, in RenewalOrderInput) (Created, error) {
	userID, err := customerUser(ctx)
	if err != nil {
		return Created{}, err
	}
	p, err := principal(ctx)
	if err != nil {
		return Created{}, err
	}
	actor := actorFrom(p)
	if err := rejectNUL("coupon_code", in.CouponCode); err != nil {
		return Created{}, err
	}

	var created Created
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.rejectDeleted(ctx, userID); err != nil {
			return err
		}
		sub, err := s.subs.Lock(ctx, in.SubscriptionID, &userID)
		if err != nil {
			return err
		}
		created, _, err = s.placeRenewal(ctx, renewalDraft{
			Sub:      sub,
			PriceID:  in.PriceID,
			UserID:   userID,
			Checkout: in.Checkout,
			Actor:    actor,
			Audit:    ActionRenewalCreated,
		})
		if err != nil {
			return err
		}
		return s.completeCreate(ctx, created.OrderID, func() (idemsvc.Response, error) {
			if in.Reply == nil {
				return idemsvc.Response{}, nil
			}
			return in.Reply(created)
		})
	})
	if err != nil {
		return Created{}, err
	}
	return created, nil
}

// renewalDraft 是一张续费单的输入（用户端与后台人工单共用）。调用方已锁住 Sub。
type renewalDraft struct {
	Sub subsvc.Subscription
	// PriceID 为 nil 时续订阅当前的价格档
	PriceID  *uuid.UUID
	UserID   uuid.UUID
	Checkout Checkout
	Manual   *manualDraft
	Actor    Actor
	// Audit 为空时不写审计（人工单自己写）
	Audit string
	// Reseller 为真是分销续费：单价按 DiscountBP 打折（resellerPrice），走分销单的结账口径（draft.Reseller）
	Reseller   bool
	DiscountBP int
	// ShopAmount 非 nil 是分站续费单（channel = shop）：单价是分站售价，拿货价按 DiscountBP 从零售价算，记进 draft.ShopCost
	ShopAmount *decimal.Decimal
}

// placeRenewal 在调用方事务里建一张续费单：订阅未停用、没有未完结的续费或变更单，价格档属于订阅的套餐。
func (s *Service) placeRenewal(ctx context.Context, d renewalDraft) (Created, model.Order, error) {
	sub := d.Sub
	offer, price, err := s.priceRenewal(ctx, d, s.clock())
	if err != nil {
		return Created{}, model.Order{}, err
	}
	var shopCost *decimal.Decimal
	if d.ShopAmount != nil {
		if price, shopCost, err = shopPricing(price, *d.ShopAmount, d.DiscountBP); err != nil {
			return Created{}, model.Order{}, err
		}
	}
	// 版本用套餐当前版本：订阅套餐老用户下周期切到它，续的这期按它算
	item, err := renewalOrderItem(sub, offer.Version, price, offer.Plan.Name)
	if err != nil {
		return Created{}, model.Order{}, err
	}
	subID := sub.ID
	return s.place(ctx, draft{
		Kind:           KindRenewal,
		Reseller:       d.Reseller,
		ShopCost:       shopCost,
		UserID:         d.UserID,
		Subtotal:       price.UnitAmount,
		CouponPlanID:   &sub.PlanID,
		SubscriptionID: &subID,
		Item:           item,
		Checkout:       d.Checkout,
		Manual:         d.Manual,
		Actor:          d.Actor,
		AuditAction:    d.Audit,
		AuditData: map[string]any{
			"subscription_id": sub.ID.String(),
			"price_id":        price.ID.String(),
		},
	})
}

// priceRenewal 判一份现在能不能续、按哪个价（分销的已打折）：建续费单与分销续费报价共用，只读。
func (s *Service) priceRenewal(ctx context.Context, d renewalDraft, now time.Time) (catalogsvc.Offer, catalogsvc.Price, error) {
	sub := d.Sub
	if !sub.StateAt(now).AcceptsChange() {
		return catalogsvc.Offer{}, catalogsvc.Price{}, subsvc.ErrRenewalWindowClosed
	}
	if err := s.openChangeConflict(ctx, sub.ID, now); err != nil {
		return catalogsvc.Offer{}, catalogsvc.Price{}, err
	}
	priceID := d.PriceID
	if priceID == nil {
		priceID = sub.Price.PriceID
	}
	if priceID == nil {
		return catalogsvc.Offer{}, catalogsvc.Price{}, errs.Newf(errs.Conflict, "这一份没有记录原来的价格，请选一个时长再续费")
	}
	uid := d.UserID
	// 续费不锁套餐行（Lock: false）：价格行由冻结触发器钉死不可改，
	// 锁了只会让同套餐的续费与新购在整段建单事务里排队，还多出一条与结算成环的路径，不值得。
	// 不锁的代价只在后台恰好同时关掉「允许续费」或下架价格的那一瞬间：这张单按改之前的状态建成，可接受。
	offer, err := s.catalog.Offer(ctx, *priceID, catalogsvc.OfferRequest{
		Use:    catalogsvc.UseRenewal,
		UserID: &uid,
		PlanID: &sub.PlanID,
		Manual: d.Manual != nil,
		Lock:   false,
		Now:    now,
	})
	if err != nil {
		return catalogsvc.Offer{}, catalogsvc.Price{}, err
	}
	price := offer.Price
	if d.Reseller {
		price.UnitAmount = resellerPrice(price.UnitAmount, d.DiscountBP)
	}
	return offer, price, nil
}

// CreateTopup 用户端充值。
func (s *Service) CreateTopup(ctx context.Context, in TopupInput) (TopupCreated, error) {
	userID, err := customerUser(ctx)
	if err != nil {
		return TopupCreated{}, err
	}
	p, err := principal(ctx)
	if err != nil {
		return TopupCreated{}, err
	}
	actor := actorFrom(p)

	cents, err := money.ToCents(in.Amount)
	if err != nil {
		return TopupCreated{}, errs.Invalid(map[string]string{"amount": "金额格式不正确"})
	}
	if cents < TopupMinCents {
		return TopupCreated{}, errs.Invalid(map[string]string{"amount": "充值金额太小"})
	}
	if cents > TopupMaxCents {
		return TopupCreated{}, errs.Invalid(map[string]string{"amount": "单次充值金额超出上限"})
	}

	var topup TopupCreated
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.rejectDeleted(ctx, userID); err != nil {
			return err
		}
		created, _, err := s.place(ctx, draft{
			Kind:        KindTopup,
			UserID:      userID,
			Subtotal:    in.Amount,
			Checkout:    Checkout{Origin: in.Origin},
			Actor:       actor,
			AuditAction: ActionTopupCreated,
		})
		if err != nil {
			return err
		}
		topup = TopupCreated{
			OrderID: created.OrderID,
			OrderNo: created.OrderNo,
			Amount:  in.Amount,
		}
		return s.completeCreate(ctx, created.OrderID, func() (idemsvc.Response, error) {
			if in.Reply == nil {
				return idemsvc.Response{}, nil
			}
			return in.Reply(topup)
		})
	})
	if err != nil {
		return TopupCreated{}, err
	}
	return topup, nil
}
