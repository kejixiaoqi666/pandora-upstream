package service

import (
	"context"
	"fmt"
	"time"

	"github.com/aegispanel/aegis/internal/module/commission/model"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// 转人工复核的原因（review_reason，库里限 200 字）。
const (
	reviewSameSource         = "推荐人与购买人来自同一来源地址"
	reviewSourceCheckFailed  = "同源检查失败，需人工确认推荐人与购买人是否同源"
	reviewSourceCheckMissing = "同源检查未装配，需人工确认推荐人与购买人是否同源"
	// reviewUnderfundedPrefix 是解冻时待结科目余额不足转复核的原因开头（后面跟金额，见 settleOne）。
	reviewUnderfundedPrefix = "待结佣金科目余额不足"
	// reviewRefundedReason 是订单付了款、随后整单退回余额时转复核的原因（FlagRefundedOrder）；这种只能作废。
	reviewRefundedReason = "订单已退款，请作废"
)

// OnOrderPaid 实现 ordersvc.PaidHook：在订单结算事务里按多级分销与单独设置给各级邀请人计提冻结中的佣金；
// 已注销的邀请人等同比例 0（跳过、仍占他那一级）。
// 分销商渠道订单（o.Reseller）一律不计邀请佣金（用户 11-24 定）；分站单（o.ShopProfit 非 nil）只给分销商本人记分站收益（accrueShop）。
// 没有推荐人、费率为 0、「首单」口径下不是首单、佣金截断后为 0、这一单已经计提过，都是正常情况，返回 nil。
//
// 锁序：order 调用时已持有平台收入科目；「首单」口径再加被推荐人咨询锁；记账依次锁各级受益人的待结佣金科目
// （都排在平台收入之后），计提都被平台收入科目串行化，不会互相死锁；不碰套餐、券、订阅。
func (s *Service) OnOrderPaid(ctx context.Context, o ordersvc.PaidOrder) error {
	if o.ShopProfit != nil {
		return s.accrueShop(ctx, o)
	}
	if !o.Total.IsPositive() || o.Kind == ordersvc.KindTopup || o.Reseller {
		return nil
	}
	refs, err := s.needRefs()
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		direct, err := refs.ReferrerOf(ctx, o.UserID)
		if err != nil || direct == nil || *direct == o.UserID {
			return err
		}
		cfg, err := s.settings.Commission(ctx)
		if err != nil {
			return err
		}
		rate, scope, err := s.orderTerms(ctx, *direct, cfg)
		if err != nil {
			return err
		}
		if rate <= 0 {
			return nil
		}
		// 支付回调重放、人工补结算时同一单可能再进来：任何一级记过就整单不再记（已作废的也算）。
		exists, err := s.repo.OrderHasEntries(ctx, o.OrderID)
		if err != nil || exists {
			return err
		}
		if scope == settingssvc.CommissionScopeFirstOrder {
			// 「首单」按佣金记录判：被推荐人已有别的订单计过佣，这一单就不再计。
			// 已作废（voided）的条目也算「已有首单」（用户 10-13 定）：首单佣金被复核作废后，第二单不再计佣。
			// 先锁被推荐人：不同订单不共用平台收入科目锁，不加这把锁会并发各计一条
			if err := s.repo.LockReferee(ctx, o.UserID); err != nil {
				return err
			}
			earlier, err := s.repo.RefereeHasOtherEntry(ctx, o.UserID, o.OrderID)
			if err != nil || earlier {
				return err
			}
		}
		rateBP := RateBP(rate)
		if !Amount(o.Total, rateBP).IsPositive() {
			return nil
		}
		dist, err := s.settings.CommissionDistribution(ctx)
		if err != nil {
			return err
		}
		list, err := beneficiaries(ctx, o.UserID, *direct, dist, refs.ReferrerOf, s.notEarning)
		if err != nil {
			return err
		}

		paidAt := o.PaidAt
		if paidAt.IsZero() {
			paidAt = s.clock()
		}
		frozenUntil := paidAt.Add(time.Duration(cfg.FreezeDays) * 24 * time.Hour)
		var paymentID *uuid.UUID
		if o.PaymentID != uuid.Nil {
			pid := o.PaymentID
			paymentID = &pid
		}

		for _, b := range list {
			amount := LevelAmount(o.Total, rateBP, b.SharePercent)
			if !amount.IsPositive() {
				continue
			}
			reviewReason, err := s.sourceReview(ctx, b.UserID, o)
			if err != nil {
				return err
			}
			memo := "分销佣金计提"
			if b.Level != 1 {
				memo = fmt.Sprintf("分销佣金计提（第 %d 级）", b.Level)
			}
			txnID, err := s.ledger.Post(ctx, ledgersvc.Posting{
				Kind:       ledgersvc.KindCommissionAccrued,
				SourceType: ledgersvc.SourceOrder,
				SourceID:   o.OrderID,
				Memo:       memo,
				Legs: []ledgersvc.Leg{
					{Account: ledgersvc.PlatformAccount(ledgersvc.PlatformRevenue, ledgersvc.RefMain), Direction: ledgersvc.Debit, Amount: amount},
					{Account: ledgersvc.UserAccount(ledgersvc.UserCommissionPending, b.UserID), Direction: ledgersvc.Credit, Amount: amount},
				},
			})
			if err != nil {
				return err
			}
			// UNIQUE (order_id, level) 与 (order_id, referrer_user_id) 兜底：并发重放时第二笔撞索引，整笔结算回滚
			if err := s.repo.InsertEntry(ctx, &model.Entry{
				ReferrerUserID:   b.UserID,
				RefereeUserID:    o.UserID,
				OrderID:          o.OrderID,
				OrderNo:          o.OrderNo,
				PaymentID:        paymentID,
				BaseAmount:       o.Total,
				RateBP:           rateBP,
				Level:            b.Level,
				SharePercent:     b.SharePercent,
				CommissionAmount: amount,
				Status:           EntryPending,
				FrozenUntil:      frozenUntil,
				ReviewRequired:   reviewReason != nil,
				ReviewReason:     reviewReason,
				AccrualTxnID:     txnID,
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// sourceReview 做同源检查，返回复核原因（不需复核时为 nil）。
// 失败即关：没装配、查询出错都照样计提，但转人工复核、不自动解冻；查询放在保存点里，出错不连累结算事务。
// 只有保存点本身失败（事务已不可用）时返回错误。
func (s *Service) sourceReview(ctx context.Context, referrer uuid.UUID, o ordersvc.PaidOrder) (*string, error) {
	reason := func(r string) *string { return &r }
	if s.sources == nil {
		plog.From(ctx).Warn("commission: 同源检查未装配，佣金转人工复核", zap.String("order_id", o.OrderID.String()))
		return reason(reviewSourceCheckMissing), nil
	}
	var same bool
	probeErr, txErr := s.repo.Probe(ctx, func(ctx context.Context) error {
		var err error
		same, err = s.sources.SharesSource(ctx, referrer, o.UserID)
		return err
	})
	if txErr != nil {
		return nil, txErr
	}
	if probeErr != nil {
		plog.From(ctx).Warn("commission: 同源检查失败，佣金转人工复核",
			zap.String("order_id", o.OrderID.String()), zap.Error(probeErr))
		return reason(reviewSourceCheckFailed), nil
	}
	if same {
		return reason(reviewSameSource), nil
	}
	return nil, nil
}
