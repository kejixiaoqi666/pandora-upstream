package service

import (
	"context"
	"fmt"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// CorrectRecoveredRefund 把已扣回的错退款从人工调账科目转回收入，不触碰用户余额。
// 交易发生时间保留执行时间；报表按被纠正的退款发生日归属。
func (s *Service) CorrectRecoveredRefund(ctx context.Context, refund, recovery uuid.UUID, apply bool) (decimal.Decimal, error) {
	var amount decimal.Decimal
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		if refund == uuid.Nil || recovery == uuid.Nil || refund == recovery {
			return ErrInvalidPosting
		}
		if err := s.repo.LockRefundCorrection(ctx); err != nil {
			return err
		}
		exists, err := s.repo.CorrectionExists(ctx, refund, recovery)
		if err != nil {
			return err
		}
		if exists {
			return ErrDuplicatePosting
		}
		original, err := s.repo.CorrectionLegs(ctx, refund)
		if err != nil {
			return err
		}
		recovered, err := s.repo.CorrectionLegs(ctx, recovery)
		if err != nil {
			return err
		}
		if len(original) != 2 || len(recovered) != 2 {
			return ErrInvalidPosting
		}
		var user uuid.UUID
		revenueLegs, userLegs := 0, 0
		for _, leg := range original {
			if leg.Kind != string(KindPlanChangeRefund) {
				return ErrInvalidPosting
			}
			switch {
			case leg.AccountType == string(UserBalance) && leg.Direction == string(Credit) && leg.OwnerUserID != nil:
				userLegs++
				user = *leg.OwnerUserID
				amount = leg.Amount
			case leg.AccountType == string(PlatformRevenue) && leg.OwnerRef == RefMain && leg.Direction == string(Debit):
				revenueLegs++
			default:
				return ErrInvalidPosting
			}
		}
		if userLegs != 1 || revenueLegs != 1 || user == uuid.Nil || !amount.IsPositive() {
			return ErrInvalidPosting
		}
		for _, leg := range original {
			if !leg.Amount.Equal(amount) {
				return ErrInvalidPosting
			}
		}
		recoveryUserLegs, suspenseLegs := 0, 0
		for _, leg := range recovered {
			if leg.Kind != string(KindBalanceAdjusted) || !leg.Amount.Equal(amount) || leg.OccurredAt.Before(original[0].OccurredAt) {
				return ErrInvalidPosting
			}
			switch {
			case leg.AccountType == string(UserBalance) && leg.Direction == string(Debit) && leg.OwnerUserID != nil && *leg.OwnerUserID == user:
				recoveryUserLegs++
			case leg.AccountType == string(Suspense) && leg.OwnerRef == RefManualAdjust && leg.Direction == string(Credit):
				suspenseLegs++
			default:
				return ErrInvalidPosting
			}
		}
		if recoveryUserLegs != 1 || suspenseLegs != 1 {
			return ErrInvalidPosting
		}
		// 一次按科目 ID 加锁，与调余额共用行锁，核验期间不能并发补回。
		if _, err := s.lockAccounts(ctx, []AccountRef{PlatformAccount(Suspense, RefManualAdjust), PlatformAccount(PlatformRevenue, RefMain), UserAccount(UserBalance, user)}); err != nil {
			return err
		}
		net, err := s.repo.NetRecovered(ctx, user, original[0].OccurredAt)
		if err != nil {
			return err
		}
		if !net.Equal(amount) {
			return fmt.Errorf("%w: 人工调整净扣回与原退款不一致", ErrInvalidPosting)
		}
		if !apply {
			return nil
		}
		// 复用人工调账类型；专用来源绑定原错退款，备注绑定实际扣回交易，均用于防重。
		_, err = s.postChecked(ctx, Posting{Kind: KindBalanceAdjusted, SourceType: "refund_correction", SourceID: refund, Memo: fmt.Sprintf("错误退款扣回重分类：%s", recovery), Legs: []Leg{
			{Account: PlatformAccount(Suspense, RefManualAdjust), Direction: Debit, Amount: amount},
			{Account: PlatformAccount(PlatformRevenue, RefMain), Direction: Credit, Amount: amount},
		}})
		if err != nil {
			return err
		}
		return s.audit.Write(ctx, auditsvc.Event{Action: "balance.adjusted", ResourceType: "ledger_transaction", ResourceID: &refund, Data: map[string]any{"reason": "已扣回错误退款重分类，不改变用户余额", "amount": amount.StringFixed(2), "recovery": recovery.String()}})
	})
	return amount, err
}
