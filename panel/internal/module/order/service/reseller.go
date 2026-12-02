package service

// 分销中心的订单（批 9，2026-11-13 用户定）：分销商用自己的余额按后台定的统一折扣批量开套餐、续费，销毁时按剩余价值退回余额。
// 分销单 channel = reseller：只有新购与续费、不收券（库里 CHECK orders_reseller_shape）、不过门户的购买限制、
// 必须余额全额付清（当场履约，走 settleZeroPay，不计佣）、不发付款通知（PaidForNotify 只取 retail）。
// 一批的每一份都是一张单（订单与订阅一一对应，source_order_id 唯一），整批在一个事务里：余额不够或超了每日上限整批回滚。

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 订单的销售渠道（orders.channel）。
const (
	ChannelRetail   = "retail"
	ChannelReseller = "reseller"
)

const (
	// ResellerBatchMax 是一批最多开几份（也是续费一批最多几份）。
	ResellerBatchMax = 200
	// ResellerDiscountBPMax 是分销折扣的上限（万分比）：10000 = 全免。
	ResellerDiscountBPMax = 10000

	// ActionResellerOpened 是分销中心批量开通的审计动作（一批一条，带份数与金额）。
	ActionResellerOpened = "order.reseller_opened"
	// ActionResellerRenewed 是分销中心批量续费的审计动作。
	ActionResellerRenewed = "order.reseller_renewed"
	// ActionResellerRefunded 是分销销毁退款的审计动作（订阅那边另记 subscription.destroyed_by_reseller）。
	ActionResellerRefunded = "order.reseller_refunded"
)

var (
	// ErrResellerBalance 是余额不够付这一批：分销单只用余额。
	ErrResellerBalance = errs.Newf(errs.Conflict, "余额不够，请先充值")
	// errResellerShape 是分销单带了券、或不是新购与续费（调用方的程序错误，前端不会这样传）。
	errResellerShape = errs.Newf(errs.ValidationFailed, "分销订单只能新开或续费，不能用优惠码")
)

// errResellerDailyLimit 是今天开的份数到了上限。
func errResellerDailyLimit(limit, used int) error {
	left := max(limit-used, 0)
	return errs.Newf(errs.Conflict, "每天最多开 "+strconv.Itoa(limit)+" 份，今天还能开 "+strconv.Itoa(left)+" 份")
}

// resellerPrice 是分销单价：零售价 × (1 − 折扣万分比)，向零截断到分（只截一次）。
func resellerPrice(retail decimal.Decimal, discountBP int) decimal.Decimal {
	bp := min(max(discountBP, 0), ResellerDiscountBPMax)
	return retail.Mul(decimal.NewFromInt(int64(ResellerDiscountBPMax - bp))).
		Div(decimal.NewFromInt(ResellerDiscountBPMax)).Truncate(2)
}

// ResellerBatch 是分销中心一次批量开通：同一个套餐、同一档价格开 len(Labels) 份。
type ResellerBatch struct {
	UserID  uuid.UUID
	PlanID  uuid.UUID
	PriceID uuid.UUID
	// Labels 是每一份的备注（分销商自己看，常是客户的订单号）；空串不起名。长度就是份数，1–ResellerBatchMax
	Labels []string
	// DiscountBP、DailyLimit 由 reseller 模块读后台设置传入：折扣万分比（0–10000）、每个分销商每天最多开几份（0 = 不限）
	DiscountBP int
	DailyLimit int
	// DayStart 是站点时区的今天零点：每日上限从这里数
	DayStart time.Time
	Actor    Actor
}

// ResellerOpened 是一批开通的结果，SubscriptionIDs 与 Labels 一一对应。
type ResellerOpened struct {
	SubscriptionIDs []uuid.UUID
	UnitPrice       decimal.Decimal
	Total           decimal.Decimal
}

// OpenResellerBatch 在 ctx 的事务里（没有就自己开）批量开分销订阅：拿本人的分销咨询锁数今天开过的份数，
// 余额先整批核一遍，再逐份建单、余额扣款、当场开通（待激活的分销订阅）。任一份失败整批回滚。
func (s *Service) OpenResellerBatch(ctx context.Context, in ResellerBatch) (ResellerOpened, error) {
	n := len(in.Labels)
	if n < 1 || n > ResellerBatchMax {
		return ResellerOpened{}, errs.Invalid(map[string]string{"count": "一次开 1–" + strconv.Itoa(ResellerBatchMax) + " 份"})
	}
	labels := make([]*string, n)
	for i, raw := range in.Labels {
		if err := rejectNUL("labels", raw); err != nil {
			return ResellerOpened{}, err
		}
		l, err := subsvc.NormalizeLabel(raw)
		if err != nil {
			return ResellerOpened{}, errs.Invalid(map[string]string{"labels": "第 " + strconv.Itoa(i+1) + " 份的备注不合格（最多 " + strconv.Itoa(subsvc.MaxLabelRunes) + " 个字）"})
		}
		if l != "" {
			labels[i] = &l
		}
	}
	var out ResellerOpened
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.rejectDeleted(ctx, in.UserID); err != nil {
			return err
		}
		if err := s.repo.LockResellerOpens(ctx, in.UserID); err != nil {
			return err
		}
		if in.DailyLimit > 0 {
			used, err := s.repo.ResellerOpenedSince(ctx, in.UserID, in.DayStart)
			if err != nil {
				return err
			}
			if used+n > in.DailyLimit {
				return errResellerDailyLimit(in.DailyLimit, used)
			}
		}
		now := s.clock()
		uid := in.UserID
		offer, err := s.catalog.Offer(ctx, in.PriceID, catalogsvc.OfferRequest{
			Use: catalogsvc.UseNew, UserID: &uid, PlanID: &in.PlanID, Lock: true, Now: now,
		})
		if err != nil {
			return err
		}
		price := offer.Price
		price.UnitAmount = resellerPrice(price.UnitAmount, in.DiscountBP)
		total := price.UnitAmount.Mul(decimal.NewFromInt(int64(n)))
		available, err := s.ledger.Balance(ctx, in.UserID)
		if err != nil {
			return err
		}
		if available.LessThan(total) {
			return ErrResellerBalance
		}
		out = ResellerOpened{SubscriptionIDs: make([]uuid.UUID, 0, n), UnitPrice: price.UnitAmount, Total: total}
		for i := range n {
			item, err := newOrderItemFromOffer(offer, price)
			if err != nil {
				return err
			}
			_, o, err := s.place(ctx, draft{
				Kind:     KindNew,
				Reseller: true,
				UserID:   in.UserID,
				Subtotal: price.UnitAmount,
				Label:    labels[i],
				Item:     item,
				Actor:    in.Actor,
			})
			if err != nil {
				return err
			}
			if o.SubscriptionID == nil {
				return errs.Wrap(errs.Internal, fmt.Errorf("order: 分销新购单 %s 履约后没有订阅", o.OrderNo))
			}
			out.SubscriptionIDs = append(out.SubscriptionIDs, *o.SubscriptionID)
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionResellerOpened,
			ResourceType: "user",
			ResourceID:   &uid,
			Data: map[string]any{
				"plan_id":     in.PlanID.String(),
				"price_id":    in.PriceID.String(),
				"count":       n,
				"unit_price":  price.UnitAmount.StringFixed(2),
				"total":       total.StringFixed(2),
				"discount_bp": in.DiscountBP,
			},
		})
	})
	if err != nil {
		return ResellerOpened{}, err
	}
	return out, nil
}

// ResellerRenewals 是分销中心一次批量续费：每一份各续一期（PriceID 为 nil 时续各自原来的价格档）。
type ResellerRenewals struct {
	UserID          uuid.UUID
	SubscriptionIDs []uuid.UUID
	PriceID         *uuid.UUID
	DiscountBP      int
	Actor           Actor
}

// ResellerRenewed 是一批续费的结果。
type ResellerRenewed struct {
	Count int
	Total decimal.Decimal
}

// RenewResellerBatch 在 ctx 的事务里批量续分销订阅：按订阅 id 升序逐份锁订阅、建续费单、余额扣款、当场续期；
// 待激活的接在占位期末之后（客户第一次用时整体平移）。任一份失败（余额不够、不是自己的分销订阅、已停用、一次性套餐不能续）整批回滚。
func (s *Service) RenewResellerBatch(ctx context.Context, in ResellerRenewals) (ResellerRenewed, error) {
	ids := uniqueIDs(in.SubscriptionIDs)
	if len(ids) < 1 || len(ids) > ResellerBatchMax {
		return ResellerRenewed{}, errs.Invalid(map[string]string{"subscription_ids": "一次续 1–" + strconv.Itoa(ResellerBatchMax) + " 份"})
	}
	var out ResellerRenewed
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.rejectDeleted(ctx, in.UserID); err != nil {
			return err
		}
		out = ResellerRenewed{Total: decimal.Zero}
		for _, id := range ids {
			sub, err := s.subs.LockReseller(ctx, id, in.UserID)
			if err != nil {
				return err
			}
			created, _, err := s.placeRenewal(ctx, renewalDraft{
				Sub: sub, PriceID: in.PriceID, UserID: in.UserID, Actor: in.Actor,
				Reseller: true, DiscountBP: in.DiscountBP,
			})
			if err != nil {
				return err
			}
			out.Count++
			out.Total = out.Total.Add(created.Total)
		}
		uid := in.UserID
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionResellerRenewed,
			ResourceType: "user",
			ResourceID:   &uid,
			Data: map[string]any{
				"count":       out.Count,
				"total":       out.Total.StringFixed(2),
				"discount_bp": in.DiscountBP,
			},
		})
	})
	if err != nil {
		return ResellerRenewed{}, err
	}
	return out, nil
}

// DestroyReseller 销毁一份分销订阅并按剩余价值退回余额（同一事务；锁序：订阅 → 平台收入与用户余额）。
// 剩余价值与换套餐同一份折算（prorationCredit）；还没被客户用过（待激活）的按占位起点算，即全额退回这份付过的钱。
// 退款记 reseller_refund（借 平台收入 / 贷 用户余额，来源是订阅，同一份只退一次）。返回退了多少。
func (s *Service) DestroyReseller(ctx context.Context, userID, subID uuid.UUID, actor Actor) (decimal.Decimal, error) {
	var refund decimal.Decimal
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		sub, err := s.subs.LockReseller(ctx, subID, userID)
		if err != nil {
			return err
		}
		if _, open, err := s.repo.OpenChangeOrder(ctx, sub.ID); err != nil {
			return err
		} else if open {
			return ErrOpenChange
		}
		b, err := s.loadBasis(ctx, sub)
		if err != nil {
			return err
		}
		if sub.ActivationPending {
			// 客户还没用过：原数退回这一份本周期付过的钱（开通与待激活期间的续费），不按时间比例折
			refund = decimal.Max(b.Value, decimal.Zero)
		} else {
			refund, _ = prorationCredit(b, s.clock())
		}
		if err := s.subs.ResellerDestroy(ctx, sub.ID, userID, subActor(actor)); err != nil {
			return err
		}
		if refund.IsPositive() {
			if _, err := s.ledger.Post(ctx, ledgersvc.Posting{
				Kind:       ledgersvc.KindResellerRefund,
				SourceType: ledgersvc.SourceSubscription,
				SourceID:   sub.ID,
				Memo:       "分销订阅销毁，剩余价值退回余额",
				Legs: []ledgersvc.Leg{
					{Account: ledgersvc.PlatformAccount(ledgersvc.PlatformRevenue, ledgersvc.RefMain), Direction: ledgersvc.Debit, Amount: refund},
					{Account: ledgersvc.UserAccount(ledgersvc.UserBalance, userID), Direction: ledgersvc.Credit, Amount: refund},
				},
			}); err != nil {
				return err
			}
		}
		id := sub.ID
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionResellerRefunded,
			ResourceType: "subscription",
			ResourceID:   &id,
			Data: map[string]any{
				"user_id": userID.String(),
				"refund":  refund.StringFixed(2),
				"pending": sub.ActivationPending,
			},
		})
	})
	if err != nil {
		return decimal.Zero, err
	}
	return refund, nil
}

// uniqueIDs 去掉零值与重复，按 id 升序（多份订阅在同一事务里按这个顺序锁，防死锁）。
func uniqueIDs(ids []uuid.UUID) []uuid.UUID {
	seen := make(map[uuid.UUID]struct{}, len(ids))
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id == uuid.Nil {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out
}
