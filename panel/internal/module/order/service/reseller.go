package service

// 分销中心的订单（批 9，2026-11-13 用户定）：分销商用自己的余额按后台定的统一折扣批量开套餐、续费，销毁时按剩余价值退回余额。
// 分销单 channel = reseller：只有新购与续费、不收券（库里 CHECK orders_reseller_shape）、不过用户端的购买限制、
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
	"github.com/aegispanel/aegis/internal/module/order/repo"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 订单的销售渠道（orders.channel）。
const (
	ChannelRetail   = "retail"
	ChannelReseller = "reseller"
	// ChannelShop 是分销商分站上客户付款的单（storefront.go）
	ChannelShop = "shop"
)

const (
	// ResellerBatchMax 是一批最多开几份（也是续费一批最多几份）。
	ResellerBatchMax = 200
	// bpScale 是万分比的分母（10000 = 100%），不是折扣上限；上限只有 settings 的 ResellerDiscountBPMax 一处（与 00150 的 CHECK 同值）。
	bpScale = 10000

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

// resellerPrice 是分销单价：零售价 × (1 − 折扣万分比)，向零截断到分（只截一次）。折扣收在 0–ResellerDiscountBPMax（最低一折）。
func resellerPrice(retail decimal.Decimal, discountBP int) decimal.Decimal {
	bp := min(max(discountBP, 0), settingssvc.ResellerDiscountBPMax)
	return retail.Mul(decimal.NewFromInt(int64(bpScale - bp))).
		Div(decimal.NewFromInt(bpScale)).Truncate(2)
}

// ResellerBatch 是分销中心一次批量开通：同一个套餐、同一档价格开 len(Labels) 份。
type ResellerBatch struct {
	UserID  uuid.UUID
	PlanID  uuid.UUID
	PriceID uuid.UUID
	// Labels 是每一份的备注（分销商自己看，常是客户的订单号）；空串不起名。长度就是份数，1–ResellerBatchMax
	Labels []string
	// DiscountBP、DailyLimit 由 reseller 模块读后台设置传入：折扣万分比（0–settings 的 ResellerDiscountBPMax）、每个分销商每天最多开几份（0 = 不限）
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
	if err := checkRenewalCount(ids); err != nil {
		return ResellerRenewed{}, err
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

// ResellerRenewalQuote 是一批续费提交前的报价。
type ResellerRenewalQuote struct {
	Count   int
	Total   decimal.Decimal
	Balance decimal.Decimal
	// Pending 是其中客户还没用过的份数：到期日要等第一次用才定，不算进下面两个日期
	Pending int
	// EarliestEnd、LatestEnd 是用过的那些续完之后最早与最晚的到期日；全是没用过的为 nil
	EarliestEnd, LatestEnd *time.Time
}

// QuoteResellerRenewal 只读报价：能不能续、每份的价与 RenewResellerBatch 同一个 priceRenewal，不加锁、不写库。
// 余额不够不算错，照报数字，由页面写差多少。有一份续不了就整批报错，与实续一致。
func (s *Service) QuoteResellerRenewal(ctx context.Context, in ResellerRenewals) (ResellerRenewalQuote, error) {
	ids := uniqueIDs(in.SubscriptionIDs)
	if err := checkRenewalCount(ids); err != nil {
		return ResellerRenewalQuote{}, err
	}
	now := s.clock()
	out := ResellerRenewalQuote{Count: len(ids), Total: decimal.Zero}
	for _, id := range ids {
		sub, err := s.resellerSub(ctx, in.UserID, id)
		if err != nil {
			return ResellerRenewalQuote{}, err
		}
		_, price, err := s.priceRenewal(ctx, renewalDraft{
			Sub: sub, PriceID: in.PriceID, UserID: in.UserID, Reseller: true, DiscountBP: in.DiscountBP,
		}, now)
		if err != nil {
			return ResellerRenewalQuote{}, err
		}
		out.Total = out.Total.Add(price.UnitAmount)
		if sub.ActivationPending {
			out.Pending++
			continue
		}
		base, _ := subsvc.RenewalBase(sub.PeriodEnd, now, nil)
		end := subsvc.PeriodEndFor(base, priceSnap(price))
		if out.EarliestEnd == nil || end.Before(*out.EarliestEnd) {
			out.EarliestEnd = &end
		}
		if out.LatestEnd == nil || end.After(*out.LatestEnd) {
			out.LatestEnd = &end
		}
	}
	var err error
	out.Balance, err = s.ledger.Balance(ctx, in.UserID)
	return out, err
}

// checkRenewalCount 是一批续费的份数上下限。
func checkRenewalCount(ids []uuid.UUID) error {
	if len(ids) < 1 || len(ids) > ResellerBatchMax {
		return errs.Invalid(map[string]string{"subscription_ids": "一次续 1–" + strconv.Itoa(ResellerBatchMax) + " 份"})
	}
	return nil
}

// resellerSub 不加锁读 userID 名下的一份分销订阅（预估与报价用），归属口径同 LockReseller。
// 带 owner 的 Get 只看零售订阅，所以读出来再核对。
func (s *Service) resellerSub(ctx context.Context, userID, subID uuid.UUID) (subsvc.Subscription, error) {
	sub, err := s.subs.Get(ctx, subID, nil)
	if err != nil {
		return subsvc.Subscription{}, err
	}
	if sub.UserID != userID || !sub.Reseller || sub.GiftCard {
		return subsvc.Subscription{}, subsvc.ErrNotFound
	}
	return sub, nil
}

// DestroyReseller 销毁一份分销订阅并按 resellerDestroyRefund 退回余额（同一事务；锁序：订阅 → 平台收入与用户余额）。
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
		refund = resellerDestroyRefund(b, sub, s.clock())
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

// 分销销毁的退款规则（DestroyPreview.Rule）。
const (
	// ResellerRefundFlatWindow 是激活后 7 天内全退、之后不退（永久且不限流量的一次性套餐）。
	ResellerRefundFlatWindow = "flat_window"
	// ResellerRefundProrated 是按用量折算（剩余时间与剩余流量取少，与换套餐同一份折算）。
	ResellerRefundProrated = "prorated"
)

// ResellerDestroyPreview 是销毁一份分销订阅前的预估：分销中心的销毁按钮与确认弹窗据此写明按哪种规则退、预计退多少。
type ResellerDestroyPreview struct {
	Rule string
	// Refund 与随后 DestroyReseller 退的同一个函数算（resellerDestroyRefund），时间取预估这一刻
	Refund decimal.Decimal
	// ActivationPending 为真时客户还没用过，不论哪种规则都原数退回
	ActivationPending bool
	// WindowRemaining 只对 flat_window 有意义：7 天全退还剩多久（过了是 0；待激活的窗口还没开始，是整 7 天）
	WindowRemaining time.Duration
}

// PreviewResellerDestroy 只读预估销毁 owner 名下一份分销订阅会退多少：不加锁、不写库。
// 不是自己的分销订阅回 NotFound，已销毁过的回 ErrAlreadyTerminated，挂着未完成的续费或变更单回 ErrOpenChange（与 DestroyReseller 一致）。
func (s *Service) PreviewResellerDestroy(ctx context.Context, userID, subID uuid.UUID) (ResellerDestroyPreview, error) {
	sub, err := s.resellerSub(ctx, userID, subID)
	if err != nil {
		return ResellerDestroyPreview{}, err
	}
	if sub.Status == subsvc.StatusExpired && sub.RenewalClosedAt != nil {
		return ResellerDestroyPreview{}, subsvc.ErrAlreadyTerminated
	}
	// 与 DestroyReseller 同样拦未完成的续费或变更单：销毁会被拒，预估不给一个退不了的金额
	if _, open, err := s.repo.OpenChangeOrder(ctx, sub.ID); err != nil {
		return ResellerDestroyPreview{}, err
	} else if open {
		return ResellerDestroyPreview{}, ErrOpenChange
	}
	b, err := s.loadBasis(ctx, sub)
	if err != nil {
		return ResellerDestroyPreview{}, err
	}
	now := s.clock()
	out := ResellerDestroyPreview{
		Rule:              ResellerRefundProrated,
		Refund:            resellerDestroyRefund(b, sub, now),
		ActivationPending: sub.ActivationPending,
	}
	if resellerFlatRefund(b) {
		out.Rule = ResellerRefundFlatWindow
		out.WindowRemaining = resellerFlatRefundWindow
		if !sub.ActivationPending {
			out.WindowRemaining = max(resellerFlatRefundWindow-now.Sub(sub.PeriodStart), 0)
		}
	}
	return out, nil
}

// resellerFlatRefundWindow 是永久且不限流量的一次性分销订阅激活后还能全额退的时长（用户 11-30 定）。
const resellerFlatRefundWindow = 7 * 24 * time.Hour

// resellerFlatRefund 是这份分销订阅走不走「激活后 7 天内全退、之后不退」：永久且不限流量的一次性套餐。
func resellerFlatRefund(b prorationBasis) bool {
	return b.OneTime && b.Permanent && len(b.Traffic) == 0
}

// resellerDestroyRefund 是销毁一份分销订阅退回余额的钱（DestroyReseller 实退与 PreviewResellerDestroy 预估共用）：
//   - 待激活（客户还没用过）：原数退回这一份本周期付过的钱（开通与待激活期间的续费），不按时间比例折；
//   - 永久且不限流量的一次性套餐（resellerFlatRefund）：按比例折时时间比与流量比都恒为 1，用了多久都全额退，所以改成激活后 7 天内
//     全额退、到 7 天整及以后不退。激活时刻取周期起点：第一次拉取时周期整体平移到那一刻（subscription 的 activateOnFirstUse）；
//   - 其余（含永久但限流量、不限流量但有天数）：与换套餐同一份折算（prorationCredit），按剩余价值退；
//     永久限流量的按剩余流量比折，用光就退 0，不能靠 7 天全额退反复刷。
func resellerDestroyRefund(b prorationBasis, sub subsvc.Subscription, now time.Time) decimal.Decimal {
	paid := b.paid() // Value ÷ ValueDiv（今天分销订阅的基数都不除），不直接把 Value 当钱
	switch {
	case sub.ActivationPending:
		return paid
	case resellerFlatRefund(b):
		if now.Sub(sub.PeriodStart) < resellerFlatRefundWindow {
			return paid
		}
		return decimal.Zero
	}
	refund, _ := prorationCredit(b, now)
	return refund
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

// ResellerDay 是分销中心统计的一天（站点时区）。
type ResellerDay = repo.ResellerDay

// ResellerDaily 按站点时区 tz 的自然日汇总本人从 since 起的分销开通、续费（份数与花费）与销毁退款（只读）。
func (s *Service) ResellerDaily(ctx context.Context, userID uuid.UUID, since time.Time, tz string) ([]ResellerDay, error) {
	return s.repo.ResellerDaily(ctx, userID, since, tz)
}

// ResellerTotal 是一个分销商的分销单汇总（累计与 since 起）。
type ResellerTotal = repo.ResellerTotal

// ResellerTotals 汇总这几个分销商的分销开通、续费（份数与花费）与销毁退款，累计外加 since 起的一段（只读，后台列表用）。
func (s *Service) ResellerTotals(ctx context.Context, userIDs []uuid.UUID, since time.Time) ([]ResellerTotal, error) {
	return s.repo.ResellerTotals(ctx, userIDs, since)
}
