package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/commission/model"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	ordersvc "github.com/aegispanel/aegis/internal/module/order/service"
)

// accrueShop 在订单结算事务里把分站单的利润记成分销商本人（o.UserID，分站单的下单账号）的分站收益：一条冻结中的佣金条目，
// 冻结天数、解冻、提现与转余额都与邀请返利同一套（不看邀请比例、首单口径与多级分销，这些只管邀请返利）。
// 利润为 0（售价等于拿货价）不记；同一单记过就不再记（回调重放、人工补结算）。不做同源复核：受益人就是卖家本人，
// 自己在自己的分站上买，付出售价、拿回利润，没有可套的钱。
//
// 锁序同 OnOrderPaid：调用时已持平台收入科目，这里只再锁分销商的待结佣金科目（排在平台收入之后）。
func (s *Service) accrueShop(ctx context.Context, o ordersvc.PaidOrder) error {
	profit := *o.ShopProfit
	if !profit.IsPositive() {
		return nil
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		exists, err := s.repo.OrderHasEntries(ctx, o.OrderID)
		if err != nil || exists {
			return err
		}
		cfg, err := s.settings.Commission(ctx)
		if err != nil {
			return err
		}
		paidAt := o.PaidAt
		if paidAt.IsZero() {
			paidAt = s.clock()
		}
		var paymentID *uuid.UUID
		if o.PaymentID != uuid.Nil {
			pid := o.PaymentID
			paymentID = &pid
		}
		txnID, err := s.ledger.Post(ctx, ledgersvc.Posting{
			Kind:       ledgersvc.KindCommissionAccrued,
			SourceType: ledgersvc.SourceOrder,
			SourceID:   o.OrderID,
			Memo:       "分站收益计提",
			Legs: []ledgersvc.Leg{
				{Account: ledgersvc.PlatformAccount(ledgersvc.PlatformRevenue, ledgersvc.RefMain), Direction: ledgersvc.Debit, Amount: profit},
				{Account: ledgersvc.UserAccount(ledgersvc.UserCommissionPending, o.UserID), Direction: ledgersvc.Credit, Amount: profit},
			},
		})
		if err != nil {
			return err
		}
		// 库约束 commission_entries_shop_shape 钉住形状：受益人 = 下单账号、rate_bp 10000、第一级、份额 100（公式算出来就是利润）
		return s.repo.InsertEntry(ctx, &model.Entry{
			ReferrerUserID:   o.UserID,
			RefereeUserID:    o.UserID,
			OrderID:          o.OrderID,
			OrderNo:          o.OrderNo,
			PaymentID:        paymentID,
			BaseAmount:       profit,
			RateBP:           shopRateBP,
			Level:            1,
			SharePercent:     100,
			CommissionAmount: profit,
			Status:           EntryPending,
			FrozenUntil:      paidAt.Add(time.Duration(cfg.FreezeDays) * 24 * time.Hour),
			AccrualTxnID:     txnID,
			Source:           EntrySourceShop,
		})
	})
}

// shopRateBP 是分站收益条目的 rate_bp：整笔利润就是佣金（10000 = 100%）。
const shopRateBP = 10000
