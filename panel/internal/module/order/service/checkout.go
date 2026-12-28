package service

import (
	"context"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	promosvc "github.com/aegispanel/aegis/internal/module/promo/service"
)

// draft 是一张待建订单（在建单事务里组装好再交给 place）。
type draft struct {
	Kind           string
	UserID         uuid.UUID
	Subtotal       decimal.Decimal
	CouponPlanID   *uuid.UUID // 券适用范围：买套餐的订单给套餐 id；充值与流量重置不用券
	SubscriptionID *uuid.UUID
	Label          *string
	Item           *model.Item // 充值为 nil；OrderID 由 place 填
	Checkout       Checkout
	// ProrationCredit 是换套餐时原订阅的剩余价值（其余种类为 0）
	ProrationCredit decimal.Decimal
	// CapCredit 为真时剩余价值是估的（迁入订阅）：最多抵到新价（优惠后），多出的不退余额
	CapCredit bool
	// AllowWaive 为真时付不了的零头可以免（只有用户端换套餐）
	AllowWaive bool
	// Manual 非 nil 是后台人工单：不用券、不用余额
	Manual *manualDraft
	Actor  Actor
	// AuditAction 为空时 place 不写审计（人工单在线下结清之后自己写）
	AuditAction string
	AuditData   map[string]any
	// Reseller 为真是分销中心的单（channel = reseller）：不过购买限制、不收券、必须余额全额付清（当场履约），
	// 开出来的订阅是分销订阅。单价已由调用方按分销折扣算好写在 Subtotal 与订单行上
	Reseller bool
	// ShopCost 非 nil 是分销商分站上客户下的单（channel = shop，记在分销商 UserID 名下）：不过购买限制、不收券、不用余额，
	// 应付全部走渠道付款；付款后开出分销订阅。值是下单时的拿货价，利润 = Subtotal − ShopCost（调用方保证不为负）
	ShopCost *decimal.Decimal
	// SourceOf 非 nil 时新单的下单来源照抄这张单（迟到款按原单重买），不看 Checkout.Origin（source.go）
	SourceOf *model.Order
}

// manualDraft 是人工单的部分：赠送全额减免；线下已收款不受最低额限制（建单后由调用方在同一事务里结清）。
type manualDraft struct {
	Grant     bool
	Offline   bool
	Reason    string
	CreatedBy uuid.UUID
}

// balanceFor 算一单用多少余额、还要付多少：
//
//	充值、应付为 0      不用余额
//	人工单              不用余额；待用户支付的应付低于最低额回 422（用户付不了），赠送与线下已收款不受限
//	用户端                PlanBalance；换套餐的零头可以免（最多 0.99）；免不了又付不了回 422
func (s *Service) balanceFor(ctx context.Context, d draft, total decimal.Decimal) (BalancePlan, error) {
	if d.Kind == KindTopup || !total.IsPositive() {
		return BalancePlan{Applied: decimal.Zero, Payable: total}, nil
	}
	if d.ShopCost != nil {
		// 分站单是客户付款：不碰分销商的余额（低于最低付款额时也不拿余额补）
		minPay, err := s.payments.MinPayment(ctx)
		if err != nil {
			return BalancePlan{}, err
		}
		if total.LessThan(minPay) {
			return BalancePlan{}, ErrBelowMinimum
		}
		return BalancePlan{Applied: decimal.Zero, Payable: total}, nil
	}
	if d.Manual != nil {
		if !d.Manual.Grant && !d.Manual.Offline {
			minPay, err := s.payments.MinPayment(ctx)
			if err != nil {
				return BalancePlan{}, err
			}
			if manualDueBelowMinimum(total, minPay) {
				return BalancePlan{}, errManualBelowMinimum
			}
		}
		return BalancePlan{Applied: decimal.Zero, Payable: total}, nil
	}
	minPay, err := s.payments.MinPayment(ctx)
	if err != nil {
		return BalancePlan{}, err
	}
	requested := d.Checkout.UseBalance
	if d.Reseller {
		// 分销单只用余额：能扣多少扣多少，扣不满由 place 整单拒绝
		requested = total
	}
	available := decimal.Zero
	// 余额开关打开，或应付低于最低额（Forced / BelowMinimum 与开关无关）时要知道余额
	if requested.IsPositive() || total.LessThan(minPay) {
		available, err = s.ledger.Balance(ctx, d.UserID)
		if err != nil {
			return BalancePlan{}, err
		}
	}
	bal := WaiveSmallDue(PlanBalance(total, available, requested, minPay), d.AllowWaive)
	if bal.BelowMinimum {
		return BalancePlan{}, ErrBelowMinimum
	}
	return bal, nil
}

// place 在调用方事务里落单，返回结果与落库后的订单行。
func (s *Service) place(ctx context.Context, d draft) (Created, model.Order, error) {
	now := s.clock()
	lim, err := s.purchaseGate(ctx, d, now)
	if err != nil {
		return Created{}, model.Order{}, err
	}
	if (d.Reseller || d.ShopCost != nil) && (d.Checkout.CouponCode != "" || d.Manual != nil || (d.Kind != KindNew && d.Kind != KindRenewal)) {
		// 分销单只有新购与续费、不收券、不是人工单（库里 CHECK orders_reseller_shape 兜底）
		return Created{}, model.Order{}, errResellerShape
	}

	var discount decimal.Decimal
	var couponID *uuid.UUID
	var couponCode string
	if d.Kind != KindTopup && d.Manual == nil {
		couponCode = promosvc.NormalizeCode(d.Checkout.CouponCode)
		if d.Kind == KindTrafficReset || d.Kind == KindNode || d.Kind == KindBoost {
			if couponCode != "" {
				switch d.Kind {
				case KindNode:
					return Created{}, model.Order{}, ErrCouponNotForNode
				case KindBoost:
					return Created{}, model.Order{}, errCouponNotForBoost
				}
				return Created{}, model.Order{}, promosvc.ErrCouponNotForReset
			}
		} else if couponCode != "" {
			// 先锁券行、再插订单：插订单的外键检查给券行加 KEY SHARE，之后 Reserve 再锁成 FOR UPDATE 会与同券并发建单互等（40P01）
			if err := s.promo.Lock(ctx, couponCode); err != nil {
				return Created{}, model.Order{}, err
			}
			applied, err := s.promo.Evaluate(ctx, couponCode, promosvc.Target{
				UserID:   d.UserID,
				PlanID:   d.CouponPlanID,
				Subtotal: d.Subtotal,
			})
			if err != nil {
				return Created{}, model.Order{}, err
			}
			if applied != nil {
				discount = applied.Discount
				couponID = &applied.CouponID
			}
		}
	}

	// 人工赠送：新价全额减免（不带券）。不把原价记进 total：赠送没有收入
	if d.Manual != nil && d.Manual.Grant {
		discount = d.Subtotal
	}

	// 迁入订阅的估算抵扣超出新价的部分不退余额，折成天数在履约时加到新周期期末上
	var extendDays int
	if d.CapCredit {
		limit := decimal.Max(d.Subtotal.Sub(discount), decimal.Zero)
		if d.ProrationCredit.GreaterThan(limit) {
			if it := d.Item; it != nil && it.SnapshotInterval != nil && it.SnapshotIntervalCount != nil {
				extendDays = estimatedExtendDays(d.ProrationCredit.Sub(limit), d.Subtotal, *it.SnapshotInterval, *it.SnapshotIntervalCount, now)
			}
			d.ProrationCredit = limit
		}
	}

	// total 是免零头之前的应付（报价的 total 同口径，expect 按它比）；免掉的零头单独记 waived_amount
	total := OrderTotal(d.Subtotal, discount, d.ProrationCredit)

	bal, err := s.balanceFor(ctx, d, total)
	if err != nil {
		return Created{}, model.Order{}, err
	}
	if d.Reseller && bal.Payable.IsPositive() {
		// 分销单只用余额付，余额不够整单拒绝（批量开时整批回滚，不会扣了钱只开一半）
		return Created{}, model.Order{}, ErrResellerBalance
	}
	if d.Manual == nil && d.ShopCost == nil && bal.Payable.IsPositive() {
		if err := s.checkUnpaidCap(ctx, d.UserID, lim.MaxUnpaidOrders, now); err != nil {
			return Created{}, model.Order{}, err
		}
	}
	// 线下已收款而应付为 0：没有东西可收，建单之前就拒（不先履约再整笔回滚）
	if d.Manual != nil && d.Manual.Offline && !bal.Payable.IsPositive() {
		if d.Kind == KindUpgrade {
			return Created{}, model.Order{}, errOfflineChangeNothingDue
		}
		return Created{}, model.Order{}, errOfflineNothingDue
	}
	if err := checkExpect(d.Checkout.Expect, total, bal, now); err != nil {
		return Created{}, model.Order{}, err
	}
	waived := bal.Waived
	source, sourceDetail := s.resolveSource(ctx, d)

	orderNo, err := newOrderNo(now)
	if err != nil {
		return Created{}, model.Order{}, err
	}

	o := model.Order{
		OrderNo:               orderNo,
		UserID:                d.UserID,
		Kind:                  d.Kind,
		Status:                StatusPending,
		SubtotalAmount:        d.Subtotal,
		DiscountAmount:        discount,
		ProrationCreditAmount: d.ProrationCredit,
		WaivedAmount:          waived,
		ExtendDays:            extendDays,
		CreditEstimated:       d.CapCredit,
		TotalAmount:           total.Sub(waived),
		BalanceApplied:        bal.Applied,
		PayableAmount:         bal.Payable,
		PaidAmount:            decimal.Zero,
		CouponID:              couponID,
		SubscriptionID:        d.SubscriptionID,
		SubscriptionLabel:     d.Label,
		StateVersion:          1,
		ExpiresAt:             now.Add(PaymentWindow),
		Channel:               ChannelRetail,
		Source:                source,
		SourceDetail:          sourceDetail,
	}
	if d.Reseller {
		o.Channel = ChannelReseller
	}
	if d.ShopCost != nil {
		o.Channel = ChannelShop
		o.ShopCost = d.ShopCost
	}
	if d.Manual != nil {
		by := d.Manual.CreatedBy
		reason := d.Manual.Reason
		o.CreatedBy = &by
		o.ManualReason = &reason
	}

	if _, err := s.placeOrder(ctx, &o, d.Actor); err != nil {
		return Created{}, model.Order{}, err
	}

	if couponCode != "" {
		reserved, err := s.promo.Reserve(ctx, couponCode, promosvc.Target{
			UserID:   d.UserID,
			PlanID:   d.CouponPlanID,
			Subtotal: d.Subtotal,
		}, promosvc.OrderRef{ID: o.ID, No: o.OrderNo})
		if err != nil {
			return Created{}, model.Order{}, err
		}
		if reserved == nil {
			return Created{}, model.Order{}, ErrQuoteChanged
		}
		if couponID != nil && reserved.CouponID != *couponID {
			return Created{}, model.Order{}, ErrQuoteChanged
		}
		if !reserved.Discount.Equal(discount) {
			return Created{}, model.Order{}, ErrQuoteChanged
		}
		couponID = &reserved.CouponID
		discount = reserved.Discount
		o.CouponID = couponID
		o.DiscountAmount = discount
		if !OrderTotal(d.Subtotal, discount, d.ProrationCredit).Equal(total) {
			return Created{}, model.Order{}, ErrQuoteChanged
		}
	}

	if d.Item != nil {
		it := *d.Item
		it.OrderID = o.ID
		if err := s.repo.CreateItem(ctx, &it); err != nil {
			return Created{}, model.Order{}, err
		}
	}

	if bal.Payable.IsPositive() && bal.Applied.IsPositive() {
		_, err := s.ledger.HoldForOrder(ctx, ledgersvc.HoldInput{
			OrderID: o.ID,
			UserID:  d.UserID,
			Amount:  bal.Applied,
		})
		if err != nil {
			return Created{}, model.Order{}, err
		}
	}

	if err := s.emitOrderCreated(ctx, o); err != nil {
		return Created{}, model.Order{}, err
	}

	if bal.Payable.IsZero() {
		settled, err := s.settleZeroPay(ctx, o, d.Actor)
		if err != nil {
			return Created{}, model.Order{}, err
		}
		o = settled
	}

	if d.AuditAction != "" {
		auditData := map[string]any{
			"order_no": o.OrderNo,
			"kind":     d.Kind,
			"total":    o.TotalAmount.StringFixed(2),
		}
		if d.Kind == KindUpgrade {
			for k, v := range changeAuditData(o, total) {
				auditData[k] = v
			}
		}
		for k, v := range d.AuditData {
			auditData[k] = v
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action:       d.AuditAction,
			ResourceType: ResourceOrder,
			ResourceID:   &o.ID,
			Data:         auditData,
		}); err != nil {
			return Created{}, model.Order{}, err
		}
	}

	created := Created{
		OrderID:        o.ID,
		OrderNo:        o.OrderNo,
		Total:          o.TotalAmount,
		Discount:       o.DiscountAmount,
		BalanceApplied: o.BalanceApplied,
		Payable:        o.PayableAmount,
		Waived:         o.WaivedAmount,
		Status:         o.Status,
	}
	if d.Kind == KindUpgrade {
		created.Change = &ChangeAmounts{
			ProrationCredit: o.ProrationCreditAmount,
			BalanceRefund:   planChangeRefund(o.ProrationCreditAmount, o.SubtotalAmount, o.DiscountAmount),
		}
	}
	return created, o, nil
}

// changeAuditData 是换套餐单审计多记的几项：方向（免零头之前的应付为正是升级，否则降级）、
// 履约时退进余额的钱、免掉的零头（放弃的收入）。
func changeAuditData(o model.Order, total decimal.Decimal) map[string]any {
	direction := "downgrade"
	if total.IsPositive() {
		direction = "upgrade"
	}
	return map[string]any{
		"direction":        direction,
		"balance_refund":   planChangeRefund(o.ProrationCreditAmount, o.SubtotalAmount, o.DiscountAmount).StringFixed(2),
		"small_due_waived": o.WaivedAmount.StringFixed(2),
	}
}
