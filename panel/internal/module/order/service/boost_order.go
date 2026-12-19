package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	promosvc "github.com/aegispanel/aegis/internal/module/promo/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 流量加油包单（用户在流量不够时买一份，立即加到本期可用流量上，本期结束作废）。
// 档位在 catalog（plan_boosts），买到的流量走 subscription.GrantBonus（BonusBoost，与礼品卡、后台加流量同一列 bonus_value）。
// 只在生效中的订阅套餐订阅上卖；永远按原价收（不收券）；同一份同时只许一张未完结的加油包单。

var (
	errOpenBoost = errs.Newf(errs.Conflict, "这一份还有一张没付款的流量加油包订单，请先付款或取消")
	// ErrBoostNotSold 是这份套餐没有开这一档加油包（没配、或这一档已被关掉）。
	ErrBoostNotSold = errs.Newf(errs.Conflict, "这个套餐不提供这一档流量加油包")
	// errCouponNotForBoost 是加油包单带了券码：加油包永远按原价收。
	errCouponNotForBoost = errs.Newf(errs.ValidationFailed, "流量加油包不能使用优惠码")
)

// boostOffer 是一份订阅此刻买某一档加油包的报价快照。
type boostOffer struct {
	Sub      subsvc.Subscription
	PlanName string
	Version  catalogsvc.Version
	Boost    catalogsvc.Boost
}

// loadBoostTiers 取这份订阅此刻能买的全部加油包档位。能买回快照列表；不能买时 refusal 是给用户看的原因
// （不生效 subsvc.ErrNotLive；一次性套餐、不限流量或没配档位 ErrBoostNotSold；本期刚结束正在换期 ErrResetPeriodSwitching），系统错误走 err。
func (s *Service) loadBoostTiers(ctx context.Context, sub subsvc.Subscription, now time.Time) (offers []boostOffer, refusal error, err error) {
	if sub.StateAt(now) != subsvc.StateLive {
		return nil, subsvc.ErrNotLive, nil
	}
	plans, err := s.catalog.PlansByIDs(ctx, []uuid.UUID{sub.PlanID})
	if err != nil {
		return nil, nil, err
	}
	plan, ok := plans[sub.PlanID]
	if !ok {
		return nil, nil, catalogsvc.ErrNotFound
	}
	if plan.Kind != catalogsvc.KindSubscription || len(plan.Boosts) == 0 {
		return nil, ErrBoostNotSold, nil
	}
	quotas, err := s.subs.Quotas(ctx, sub.ID)
	if err != nil {
		return nil, nil, err
	}
	basis, ok := resetBasis(quotas)
	if !ok {
		return nil, ErrBoostNotSold, nil
	}
	if periodEnded(basis, now) {
		return nil, ErrResetPeriodSwitching, nil
	}
	versions, err := s.catalog.VersionsByIDs(ctx, []uuid.UUID{sub.PlanVersionID})
	if err != nil {
		return nil, nil, err
	}
	ver, ok := versions[sub.PlanVersionID]
	if !ok {
		return nil, nil, catalogsvc.ErrNoPublishedVersion
	}
	out := make([]boostOffer, 0, len(plan.Boosts))
	for _, b := range plan.Boosts {
		out = append(out, boostOffer{Sub: sub, PlanName: plan.Name, Version: ver, Boost: b})
	}
	return out, nil, nil
}

// pickBoost 在档位里取流量为 bytes 的那一档；没有回 ErrBoostNotSold。
func pickBoost(offers []boostOffer, bytes int64) (boostOffer, error) {
	for _, o := range offers {
		if o.Boost.TrafficBytes == bytes {
			return o, nil
		}
	}
	return boostOffer{}, ErrBoostNotSold
}

// boostOrderItem 组加油包的订单行：指向订阅当时的套餐与版本，没有价格档与周期，快照买下的流量；名字「流量加油包 · <套餐名>」。
func boostOrderItem(off boostOffer) *model.Item {
	planID := off.Sub.PlanID
	verID := off.Sub.PlanVersionID
	vno := off.Version.Version
	bytes := off.Boost.TrafficBytes
	return &model.Item{
		PlanID:               &planID,
		PlanVersionID:        &verID,
		BoostBytes:           &bytes,
		SnapshotName:         "流量加油包 · " + off.PlanName,
		SnapshotPlanVersion:  &vno,
		SnapshotEntitlements: "[]",
		SnapshotQuotas:       "[]",
		Quantity:             1,
		UnitAmount:           off.Boost.Price,
		LineAmount:           off.Boost.Price,
	}
}

// pendingBoostConflict 检查这份订阅的待付加油包单（回 order_pending，带 order_id，过了付款期限另带 lapsed）。
func pendingBoostConflict(ctx context.Context, s *Service, subscriptionID uuid.UUID, now time.Time) error {
	pending, ok, err := s.repo.PendingBoostOrderForSubscription(ctx, subscriptionID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	lapsed := !pending.ExpiresAt.After(now)
	msg := "你有一张还没付款的流量加油包订单，继续付款或取消后再买"
	if lapsed {
		msg = "你有一张已超过付款期限的流量加油包订单，取消后再买"
	}
	e := errs.Newf(errs.OrderPending, msg)
	e.Fields = map[string]string{"order_id": pending.ID.String()}
	if lapsed {
		e.Fields["lapsed"] = "true"
	}
	return e
}

// quoteBoostLines 流量加油包报价：每档一条（in.BoostBytes 给了只报那一档）；这份订阅不卖加油包（一次性套餐、没配档位）时回空切片。
func quoteBoostLines(ctx context.Context, s *Service, userID uuid.UUID, in QuoteInput, now time.Time) ([]Quote, error) {
	if in.SubscriptionID == nil || *in.SubscriptionID == uuid.Nil {
		return nil, errs.Invalid(map[string]string{"subscription_id": "必填"})
	}
	// 发布开关关着：与这份不卖加油包一样回空切片
	if on, err := s.released(ctx, settingssvc.SwitchReleaseTrafficBoost, userID); err != nil || !on {
		return []Quote{}, err
	}
	sub, err := s.subs.Get(ctx, *in.SubscriptionID, &userID)
	if err != nil {
		return nil, err
	}
	offers, refusal, err := s.loadBoostTiers(ctx, sub, now)
	if err != nil {
		return nil, err
	}
	if errors.Is(refusal, ErrResetPeriodSwitching) {
		// 这份卖加油包，只是此刻在两期之间：回原因让用户端据此提示，而不是当作不卖
		return nil, refusal
	}
	if refusal != nil {
		return []Quote{}, nil
	}
	if err := pendingBoostConflict(ctx, s, sub.ID, now); err != nil {
		return nil, err
	}
	if in.BoostBytes != nil {
		off, err := pickBoost(offers, *in.BoostBytes)
		if err != nil {
			return nil, err
		}
		offers = []boostOffer{off}
	}
	planID := sub.PlanID
	subID := sub.ID
	out := make([]Quote, 0, len(offers))
	for _, off := range offers {
		bytes := off.Boost.TrafficBytes
		q := Quote{
			SubscriptionID: &subID,
			PlanID:         &planID,
			BoostBytes:     &bytes,
			Subtotal:       off.Boost.Price,
			Credit:         decimal.Zero,
			Refund:         decimal.Zero,
			Discount:       decimal.Zero,
		}
		if promosvc.NormalizeCode(in.CouponCode) != "" {
			msg := errCouponNotForBoost.Message
			q.CouponError = &msg
		}
		q.Total = OrderTotal(q.Subtotal, decimal.Zero, decimal.Zero)
		out = append(out, q)
	}
	return out, nil
}

// CreateBoostOrder 用户端买流量加油包：锁订阅、复核能买、没有待付的加油包单，走 place（可用余额，不用券；应付为 0 时当场履约）。
func (s *Service) CreateBoostOrder(ctx context.Context, in BoostOrderInput) (Created, error) {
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
	if err := s.requireReleased(ctx, settingssvc.SwitchReleaseTrafficBoost, userID); err != nil {
		return Created{}, err
	}

	var created Created
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.rejectDeleted(ctx, userID); err != nil {
			return err
		}
		now := s.clock()
		sub, err := s.subs.Lock(ctx, in.SubscriptionID, &userID)
		if err != nil {
			return err
		}
		offers, refusal, err := s.loadBoostTiers(ctx, sub, now)
		if err != nil {
			return err
		}
		if refusal != nil {
			return refusal
		}
		off, err := pickBoost(offers, in.BoostBytes)
		if err != nil {
			return err
		}
		if err := pendingBoostConflict(ctx, s, sub.ID, now); err != nil {
			return err
		}
		planID := sub.PlanID
		subID := sub.ID
		created, _, err = s.place(ctx, draft{
			Kind:           KindBoost,
			UserID:         userID,
			Subtotal:       off.Boost.Price,
			SubscriptionID: &subID,
			Item:           boostOrderItem(off),
			Checkout:       in.Checkout,
			Actor:          actor,
			AuditAction:    ActionOrderCreated,
			AuditData: map[string]any{
				"subscription_id": subID.String(),
				"plan_id":         planID.String(),
				"plan_version":    off.Version.Version,
				"boost_bytes":     off.Boost.TrafficBytes,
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

// boostPayable 判断一张待付的加油包单此刻还收不收钱（结算时调，调用方已锁订阅）：订阅仍在生效中、仍是建单时的套餐、
// 仍有限额的流量配额，且作依据的那一行这一期没结束（结束了加上去马上被滚动清零）。不收时钱进挂账（CaseIneligibleSubscription）。
// 套餐版本不同不影响：加油包只看套餐。
func (s *Service) boostPayable(ctx context.Context, o model.Order, sub subsvc.Subscription, now time.Time) (bool, error) {
	if sub.StateAt(now) != subsvc.StateLive {
		return false, nil
	}
	it, err := s.onlyItem(ctx, o)
	if err != nil {
		return false, err
	}
	if it.PlanID == nil || *it.PlanID != sub.PlanID {
		return false, nil
	}
	quotas, err := s.subs.Quotas(ctx, sub.ID)
	if err != nil {
		return false, err
	}
	basis, ok := resetBasis(quotas)
	if !ok {
		return false, nil
	}
	return !periodEnded(basis, now), nil
}

// fulfilBoost 履约：把订单行快照的流量加到订阅本期的 bonus_value（备注订单号）。
func (s *Service) fulfilBoost(ctx context.Context, o model.Order) error {
	if o.SubscriptionID == nil {
		return fmt.Errorf("order: 流量加油包订单缺订阅 %s", o.ID)
	}
	it, err := s.onlyItem(ctx, o)
	if err != nil {
		return err
	}
	if it.BoostBytes == nil || *it.BoostBytes <= 0 {
		return fmt.Errorf("order: 流量加油包订单行缺流量 %s", o.ID)
	}
	uid := o.UserID
	_, err = s.subs.GrantBonus(ctx, subsvc.BonusGrant{
		SubscriptionID: *o.SubscriptionID,
		UserID:         &uid,
		Bytes:          *it.BoostBytes,
		Source:         subsvc.BonusBoost,
		Note:           o.OrderNo,
	})
	return err
}
