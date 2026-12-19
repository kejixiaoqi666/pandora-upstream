package service

// 独立节点购买（V-84 二期）：用户在用户端买一个节点商品，付款后节点授权给他自己、加进他的订阅线路。
// 买家须同时有生效的套餐订阅（独立节点是套餐之外的补充）；不能赠送、不用优惠券、不自动退款（用户 2026-11-05 定）。
// 续费（买家已有这个节点的有效授权）在原到期日上顺延一个周期。商品下架后到账的待付单不开通，钱转余额（与套餐归档同一条路）。
// 商品与价格属 catalog，授权属 subscription（履约 ApplyNodePurchase）；取价与资格见 node_shop.go。

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

var (
	// ErrCouponNotForNode 是节点购买带了优惠码：二期不支持，明说，免得用户以为折扣生效了。
	ErrCouponNotForNode = errs.Newf(errs.ValidationFailed, "购买独立节点暂不支持优惠码")
	// ErrNodeNeedsSubscription 是买家没有生效中的套餐订阅：独立节点只在订阅里下发，先买套餐。
	ErrNodeNeedsSubscription = needSubscription()
)

func needSubscription() *errs.Error {
	e := errs.Newf(errs.Conflict, "购买独立节点需要先有一份生效中的套餐订阅，请先购买套餐")
	e.Fields = map[string]string{"reason": "need_subscription"}
	return e
}

// requireLiveSubscription 买家手里没有生效中的订阅时回 ErrNodeNeedsSubscription。
// 已持有独立节点的买家放行：续费不要生效套餐（买了之后套餐过期不影响节点，用户 2026-11-21 定），
// 新购的资格仍由 nodePurchaseOffer 按生效订阅套餐逐个商品判。
func (s *Service) requireLiveSubscription(ctx context.Context, userID uuid.UUID) error {
	held, err := s.subs.HeldNodeGrants(ctx, userID)
	if err != nil {
		return err
	}
	if len(held) > 0 {
		return nil
	}
	us, err := s.subs.ByUser(ctx, userID)
	if err != nil {
		return err
	}
	for _, sum := range us.Subscriptions {
		if sum.State == subsvc.StateLive {
			return nil
		}
	}
	return ErrNodeNeedsSubscription
}

// pendingNodeOrderConflict 同一个节点商品已有待付单：继续付款或取消后再买。
func (s *Service) pendingNodeOrderConflict(ctx context.Context, userID, productID uuid.UUID, name string, now time.Time) error {
	pending, ok, err := s.repo.PendingNodeOrder(ctx, userID, productID)
	if err != nil || !ok {
		return err
	}
	lapsed := !pending.ExpiresAt.After(now)
	msg := "你有一张还没付款的「" + name + "」订单，继续付款或取消后再买"
	if lapsed {
		msg = "你有一张已超过付款期限的「" + name + "」订单，取消后再买"
	}
	e := errs.Newf(errs.OrderPending, msg)
	e.Fields = map[string]string{"order_id": pending.ID.String()}
	if lapsed {
		e.Fields["lapsed"] = "true"
	}
	return e
}

func nodeOrderItem(o NodeOffer) *model.Item {
	pid, prid := o.ProductID, o.PriceID
	interval, count := o.Interval, o.IntervalCount
	return &model.Item{
		NodeProductID:         &pid,
		NodePriceID:           &prid,
		SnapshotName:          o.ProductName,
		SnapshotInterval:      &interval,
		SnapshotIntervalCount: &count,
		Quantity:              1,
		UnitAmount:            o.Amount,
		LineAmount:            o.Amount,
	}
}

// quoteNodeLines 独立节点报价：商品每个在售价格档一条；续费从原授权到期日起算，否则从现在起算。
func quoteNodeLines(ctx context.Context, s *Service, userID uuid.UUID, in QuoteInput, now time.Time) ([]Quote, error) {
	if in.NodeProductID == nil || *in.NodeProductID == uuid.Nil {
		return nil, errs.Invalid(map[string]string{"node_product_id": "必填"})
	}
	if err := s.requireReleased(ctx, settingssvc.SwitchReleaseNodeShop, userID); err != nil {
		return nil, err
	}
	if err := s.requireLiveSubscription(ctx, userID); err != nil {
		return nil, err
	}
	offers, err := s.nodeProductOffers(ctx, userID, *in.NodeProductID)
	if err != nil {
		return nil, err
	}
	if len(offers) > 0 {
		if err := s.pendingNodeOrderConflict(ctx, userID, offers[0].ProductID, offers[0].ProductName, now); err != nil {
			return nil, err
		}
	}
	var couponErr *string
	if in.CouponCode != "" {
		msg := ErrCouponNotForNode.Message
		couponErr = &msg
	}
	// 续费：续了节点也用不上时每档都提示（只读一次，各档同一个节点）
	notice := subsvc.RenewalUsable
	if len(offers) > 0 && offers[0].Renewal {
		if notice, err = s.subs.NodeRenewalNotice(ctx, userID, offers[0].NodeID, offers[0].BoundSubscription, offers[0].TrafficBytes != nil); err != nil {
			return nil, err
		}
	}
	out := make([]Quote, 0, len(offers))
	for _, o := range offers {
		base := now
		if o.Renewal && o.CurrentEnd != nil && o.CurrentEnd.After(now) {
			base = *o.CurrentEnd
		}
		end := subsvc.PeriodEndFor(base, subsvc.PriceSnapshot{Interval: o.Interval, IntervalCount: o.IntervalCount})
		ps, pe := base, end
		priceID, productID := o.PriceID, o.ProductID
		q := Quote{
			NodeProductID: &productID,
			PriceID:       &priceID,
			Interval:      o.Interval,
			IntervalCount: o.IntervalCount,
			Subtotal:      o.Amount,
			Credit:        decimal.Zero,
			Refund:        decimal.Zero,
			Discount:      decimal.Zero,
			CouponError:   couponErr,
			PeriodStart:   &ps,
			PeriodEnd:     &pe,
		}
		if o.Renewal {
			q.PreviousEnd = o.CurrentEnd
			q.RenewalNotice = notice
		}
		q.Total = OrderTotal(q.Subtotal, q.Discount, decimal.Zero)
		out = append(out, q)
	}
	return out, nil
}

// CreateNodeOrder 用户端买（或续）一个独立节点。
func (s *Service) CreateNodeOrder(ctx context.Context, in NodeOrderInput) (Created, error) {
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
	if err := s.requireReleased(ctx, settingssvc.SwitchReleaseNodeShop, userID); err != nil {
		return Created{}, err
	}
	var created Created
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.rejectDeleted(ctx, userID); err != nil {
			return err
		}
		now := s.clock()
		if err := s.requireLiveSubscription(ctx, userID); err != nil {
			return err
		}
		offer, err := s.nodePurchaseOffer(ctx, userID, in.PriceID, true)
		if err != nil {
			return err
		}
		if err := s.pendingNodeOrderConflict(ctx, userID, offer.ProductID, offer.ProductName, now); err != nil {
			return err
		}
		// 节点放进哪一份：续费沿用原来绑的那份；新买或原来没绑的，按用户选的（没选取到期最晚的合格那份）
		target := offer.BoundSubscription
		if !offer.Renewal || target == nil {
			sub, err := s.subs.NodeBindTarget(ctx, userID, offer.NodeID, offer.PlanID, in.SubscriptionID)
			if err != nil {
				return err
			}
			target = &sub
		}
		// 取价时的授权是不加锁读的。锁序先订阅、后授权行（与履约、终止、改绑一致）：锁住要放进的那份和授权后再核对一次，
		// 零应付单接着在这个事务里当场履约，看到的就是取价时那个状态；变了（被改绑、收回、改成长期有效）让用户刷新重下
		// 之后（含零应付单当场履约）都用带着这组锁的 ctx
		ctx, g, held, err := s.subs.LockNodePurchase(ctx, userID, offer.NodeID, *target)
		if err != nil {
			return err
		}
		if !offer.sameHolding(g, held) {
			return errs.Newf(errs.Conflict, "这个节点的状态刚变了，刷新后再买")
		}
		created, _, err = s.place(ctx, draft{
			Kind:           KindNode,
			UserID:         userID,
			Subtotal:       offer.Amount,
			SubscriptionID: target,
			Item:           nodeOrderItem(offer),
			Checkout:       in.Checkout,
			Actor:          actor,
			AuditAction:    ActionOrderCreated,
			AuditData: map[string]any{
				"node_product": offer.ProductID.String(),
				"node":         offer.NodeID.String(),
				"renewal":      offer.Renewal,
				"subscription": target.String(),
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

// fulfilNode 节点购买单的履约：按商品找到节点，交给 subscription 落授权（新建授权或在原到期日上顺延一个周期，见 subsvc.ApplyNodePurchase）；
// 什么也没开通时退回余额（refundEmptyNodePurchase）。返回授权履约后实际放着的那份（原来那份、改放到的那份，或下单后用户自己
// 改放过去的那份），调用方把它写进订单的 subscription_id，订单与授权记的是同一份（改放的审计 node.grant_rebind_* 记原来选的与
// 实际放进的）；没放进任何一份为 nil，订单写空（与授权一致）。refunded 为真表示什么也没开、已退回余额，订单照旧。
func (s *Service) fulfilNode(ctx context.Context, o model.Order, at time.Time) (bound *uuid.UUID, refunded bool, err error) {
	it, err := s.onlyItem(ctx, o)
	if err != nil {
		return nil, false, err
	}
	if it.NodeProductID == nil || it.SnapshotInterval == nil || it.SnapshotIntervalCount == nil {
		return nil, false, fmt.Errorf("order: 节点购买订单行缺商品或周期 %s", o.ID)
	}
	prod, err := s.catalog.NodeProduct(ctx, *it.NodeProductID)
	if err != nil {
		return nil, false, err
	}
	seg, applied, err := s.subs.ApplyNodePurchase(ctx, subsvc.NodePurchase{
		UserID:        o.UserID,
		NodeID:        prod.NodeID,
		OrderID:       o.ID,
		OrderNo:       o.OrderNo,
		Interval:      *it.SnapshotInterval,
		IntervalCount: *it.SnapshotIntervalCount,
		PaidAt:        at,
		// 订单上记的是下单时选的那份；迁移 00143 之前下的单为空，履约时续费不动绑定、新建授权先不绑
		SubscriptionID: o.SubscriptionID,
		// 商品此刻的每月流量（00183）：新建授权按它设限额，续费同步限额
		TrafficBytes: prod.TrafficBytes,
	})
	if err != nil {
		return nil, false, err
	}
	// 记下这单实际买下的那一段：删节点退款按它算，后台之后改到期、再送都不挪动它（node_sales.go）
	if applied {
		bound = seg.SubscriptionID
		if err := s.repo.InsertNodePeriod(ctx, o.ID, seg.GrantID, seg.Start, seg.End); err != nil {
			return nil, false, err
		}
	}
	// 买家已持有长期有效的授权时 ApplyNodePurchase 什么也不做：这单退回余额并告警（node_refund.go）
	refunded, err = s.refundEmptyNodePurchase(ctx, o, prod.NodeID, prod.NodeName)
	return bound, refunded, err
}
