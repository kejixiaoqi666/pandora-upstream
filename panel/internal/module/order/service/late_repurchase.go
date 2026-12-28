package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	"github.com/aegispanel/aegis/internal/module/order/repo"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// LateRepurchaseWindow 是关单后多久之内到的迟到款自动按原单重买（用户 2026-11-10 定 1 分钟，容错用，不用太久）。
const LateRepurchaseWindow = time.Minute

// ActionLateRepurchased 是迟到款自动重买成功的审计动作（资源是新订单，记新旧单号）。
const ActionLateRepurchased = "order.late_repurchased"

// RepurchaseLate 实现 paymentsvc.Settler：用户取消或超时关掉的新购、续费单，关单后 1 分钟内到了款（payment 已在同一事务里
// 挂账并转入余额），按原单原样新开一张、全额用余额付掉并开通（用户 2026-11-10 定「新开一张、自动付」，并要求排除券等因素的影响）。
// 任一条件不成立回 Skipped，钱留在余额。必须全部成立：
//   - 原单是新购或续费、不是人工单；取消原因是用户取消（管理员取消、注销、下架都不算），或是超时；关单不超过 1 分钟。
//   - 转入余额的金额 = 原单应付；原单之后本人没再下同套餐的新购（新购）或同一份的续费、变更、叠加（续费），待付、已付、已开通都算。
//   - 同一价格档、价格没变；原单没用券就不用券，用了券就重新套同一张券，折扣分毫不差；总额 = 原单总额，余额全额付清（应付 0）。
//   - 套餐仍可新购或续费，份数上限、续费窗口、在途变更照常检查；新购照抄原单的副本名（名字已被占用就不买），不再拦「同款应续费」（原单已过这关）。
//
// 新单走用户端同一条建单路径（place → settleZeroPay），操作者记系统；佣金、通知与用户自己用余额买一样。
// 调用方（payment）在保存点里调它：回 Skipped 或错误都由 payment 回滚保存点，这里写了一半也没关系。
func (s *Service) RepurchaseLate(ctx context.Context, in paymentsvc.LateRepurchase) (paymentsvc.LateRepurchased, error) {
	o, ok, err := s.repo.OrderByID(ctx, in.OrderID, repo.NoLock)
	if err != nil {
		return paymentsvc.LateRepurchased{}, err
	}
	if !ok || o.UserID != in.UserID {
		return skipRepurchase("原单不存在或不属于这个用户")
	}
	if reason := s.repurchaseRefusal(o, in.Amount); reason != "" {
		return skipRepurchase(reason)
	}
	it, err := s.onlyItem(ctx, o)
	if err != nil {
		return paymentsvc.LateRepurchased{}, err
	}
	if it.PriceID == nil || it.PlanID == nil {
		return skipRepurchase("原单的订单行没有价格档")
	}
	var subID *uuid.UUID
	if o.Kind == KindRenewal {
		if o.SubscriptionID == nil {
			return skipRepurchase("续费单没有记订阅")
		}
		subID = o.SubscriptionID
	}
	// 从原单建单时起算（库里的时刻与库里的时刻比，不受应用机时钟影响）：原单之后又下、没关掉的同款单都算重复
	dup, err := s.repo.OrderedSince(ctx, o.UserID, *it.PlanID, subID, o.CreatedAt)
	if err != nil {
		return paymentsvc.LateRepurchased{}, err
	}
	if dup {
		return skipRepurchase("关单之后已经另下过同款的单")
	}
	code := ""
	if o.CouponID != nil {
		codes, err := s.promo.Codes(ctx, []uuid.UUID{*o.CouponID})
		if err != nil {
			return paymentsvc.LateRepurchased{}, err
		}
		if code = codes[*o.CouponID]; code == "" {
			return skipRepurchase("原单的券已不存在")
		}
	}
	checkout := Checkout{
		UseBalance: o.TotalAmount,
		CouponCode: code,
		// 总额、余额、应付三项任一与原单不同（券折扣变了、余额被花掉了）place 回 ErrQuoteChanged，插单之前就停
		Expect: &Expect{Total: o.TotalAmount, BalanceApplied: o.TotalAmount, Payable: decimal.Zero},
	}

	placed, err := s.placeRepurchase(ctx, o, it, checkout)
	if err != nil {
		var e *errs.Error
		if errors.As(err, &e) && e.Code != errs.Internal {
			return skipRepurchase("按原单建单不成：" + e.Message)
		}
		return paymentsvc.LateRepurchased{}, err
	}
	if reason := repurchaseMismatch(o, placed); reason != "" {
		return skipRepurchase(reason)
	}
	if err := s.audit.Write(ctx, auditsvc.Event{
		Action:       ActionLateRepurchased,
		ResourceType: ResourceOrder,
		ResourceID:   &placed.ID,
		Data: map[string]any{
			"order_no":      placed.OrderNo,
			"from_order_id": o.ID.String(),
			"from_order_no": o.OrderNo,
			"kind":          o.Kind,
			"total":         placed.TotalAmount.StringFixed(2),
		},
	}); err != nil {
		return paymentsvc.LateRepurchased{}, err
	}
	return paymentsvc.LateRepurchased{OrderID: placed.ID, OrderNo: placed.OrderNo}, nil
}

func skipRepurchase(reason string) (paymentsvc.LateRepurchased, error) {
	return paymentsvc.LateRepurchased{Skipped: reason}, nil
}

// repurchaseRefusal 是只看原单就能判的几条：种类、人工单、关单原因与时刻、金额。返回空串表示都过了。
func (s *Service) repurchaseRefusal(o model.Order, amount decimal.Decimal) string {
	if o.Kind != KindNew && o.Kind != KindRenewal {
		return "只重买新购与续费单"
	}
	if o.CreatedBy != nil || o.ManualReason != nil {
		return "人工单不重买"
	}
	if o.Channel != ChannelRetail {
		// 分站单是客户付的钱、记在分销商名下：不拿分销商的余额替客户重买（钱留在他的余额里，由他给客户补开）
		return "分销与分站单不重买"
	}
	switch {
	case o.Status == StatusCancelled && o.CancelReason != nil && *o.CancelReason == ReasonUserCancelled:
	case o.Status == StatusExpired:
	default:
		return "原单不是用户取消或超时关掉的"
	}
	closedAt := closedTime(o)
	if closedAt.IsZero() {
		return "原单没有关单时刻"
	}
	if s.clock().Sub(closedAt) > LateRepurchaseWindow {
		return "关单已超过 1 分钟"
	}
	if !amount.Equal(o.PayableAmount) {
		return "到账金额与原单应付不同"
	}
	if o.WaivedAmount.IsPositive() || o.ProrationCreditAmount.IsPositive() {
		return "原单有免零头或抵扣"
	}
	return ""
}

// closedTime 是原单关掉的时刻：取消看 cancelled_at，超时看 expired_at；没有为零值。
func closedTime(o model.Order) time.Time {
	var t *time.Time
	if o.Status == StatusCancelled {
		t = o.CancelledAt
	} else {
		t = o.ExpiredAt
	}
	if t == nil {
		return time.Time{}
	}
	return *t
}

// placeRepurchase 按原单的种类走用户端同一条建单路径，返回落库后的新单。
func (s *Service) placeRepurchase(ctx context.Context, o model.Order, it model.Item, checkout Checkout) (model.Order, error) {
	if err := s.rejectDeleted(ctx, o.UserID); err != nil {
		return model.Order{}, err
	}
	actor := Actor{Kind: ActorSystem}
	if o.Kind == KindRenewal {
		uid := o.UserID
		sub, err := s.subs.Lock(ctx, *o.SubscriptionID, &uid)
		if err != nil {
			return model.Order{}, err
		}
		_, placed, err := s.placeRenewal(ctx, renewalDraft{
			Sub:      sub,
			PriceID:  it.PriceID,
			UserID:   o.UserID,
			Checkout: checkout,
			Actor:    actor,
			Audit:    ActionRenewalCreated,
		})
		return placed, err
	}

	now := s.clock()
	uid := o.UserID
	offer, err := s.catalog.Offer(ctx, *it.PriceID, catalogsvc.OfferRequest{
		Use:    catalogsvc.UseNew,
		UserID: &uid,
		PlanID: it.PlanID,
		Lock:   true,
		Now:    now,
	})
	if err != nil {
		return model.Order{}, err
	}
	if !offer.Price.UnitAmount.Equal(o.SubtotalAmount) {
		return model.Order{}, ErrQuoteChanged
	}
	label := ""
	if o.SubscriptionLabel != nil {
		label = *o.SubscriptionLabel
	}
	us, err := s.subs.ByUser(ctx, o.UserID)
	if err != nil {
		return model.Order{}, err
	}
	if err := validateNewCopyLabel(NewOrderInput{PlanID: *it.PlanID, Label: label}, offer.Plan.Name, us, now); err != nil {
		return model.Order{}, err
	}
	if err := pendingNewOrderConflict(ctx, s, o.UserID, *it.PlanID, offer.Plan.Name, now); err != nil {
		return model.Order{}, err
	}
	item, err := newOrderItemFromOffer(offer, offer.Price)
	if err != nil {
		return model.Order{}, err
	}
	_, placed, err := s.place(ctx, draft{
		Kind:         KindNew,
		UserID:       o.UserID,
		Subtotal:     offer.Price.UnitAmount,
		CouponPlanID: it.PlanID,
		Label:        o.SubscriptionLabel,
		Item:         item,
		Checkout:     checkout,
		SourceOf:     &o,
		Actor:        actor,
		AuditAction:  ActionOrderCreated,
		AuditData: map[string]any{
			"plan_version":       offer.Version.Version,
			"late_repurchase_of": o.OrderNo,
		},
	})
	return placed, err
}

// repurchaseMismatch 核对新单与原单：价格、券、折扣、总额一致，余额全额付清并已开通。返回空串表示一致。
func repurchaseMismatch(o, n model.Order) string {
	switch {
	case n.Status != StatusFulfilled:
		return "新单没有当场开通"
	case !n.SubtotalAmount.Equal(o.SubtotalAmount):
		return "价格与原单不同"
	case !sameCoupon(o.CouponID, n.CouponID) || !n.DiscountAmount.Equal(o.DiscountAmount):
		return "券或折扣与原单不同"
	case !n.TotalAmount.Equal(o.TotalAmount) || !n.BalanceApplied.Equal(o.TotalAmount) || !n.PayableAmount.IsZero():
		return "总额或余额付款与原单不同"
	}
	return ""
}

func sameCoupon(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
