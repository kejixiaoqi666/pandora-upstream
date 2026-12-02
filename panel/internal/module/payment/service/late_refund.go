package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	ledgersvc "github.com/aegispanel/aegis/internal/module/ledger/service"
	"github.com/aegispanel/aegis/internal/module/payment/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// refundedByCallbackReason 是渠道退款通知自动收口时记的理由。
const refundedByCallbackReason = "渠道退款通知：这笔实付已由渠道原路退回"

// MarkLateRefunded 把挂账案标记为渠道已原路退款（用户已向渠道投诉并退回，这笔钱不能再转入余额）：
// 冲销挂账分录、改案状态、写审计，返回冲销交易 ID。后台人工处理，原因必填。
func (s *Service) MarkLateRefunded(ctx context.Context, caseID uuid.UUID, reason string) (uuid.UUID, error) {
	reason, err := checkLateReason(reason)
	if err != nil {
		return uuid.Nil, err
	}
	var txnID uuid.UUID
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		c, ok, err := s.repo.LockLateCase(ctx, caseID)
		if err != nil {
			return err
		}
		if !ok {
			return errs.New(errs.NotFound)
		}
		txnID, err = s.refundLateCase(ctx, c, reason)
		return err
	})
	if err != nil {
		return uuid.Nil, err
	}
	return txnID, nil
}

// refundLateCase 把已锁住的挂账案收口为渠道已原路退款：与入账挂账时的分录逐条反向——
// 借 迟到付款挂账（案金额）、借 手续费加收收入（原路退回的包含用户多付的加收部分）、贷 渠道现金（实收全额）；
// 渠道手续费支出不冲（多数渠道退款不退手续费；推测，以渠道对账单为准，不一致时人工调账）。
// 调用方已在事务里用 LockLateCase / LateCaseByPayment 锁住案行，reason 已校验。返回冲销交易 ID。
func (s *Service) refundLateCase(ctx context.Context, c model.LateCase, reason string) (uuid.UUID, error) {
	if !CanTransitionLate(LateStatus(c.Status), LateRefunded) {
		return uuid.Nil, ErrCaseResolved
	}
	pay, ok, err := s.repo.PaymentByID(ctx, c.PaymentID)
	if err != nil {
		return uuid.Nil, err
	}
	if !ok {
		return uuid.Nil, errors.New("payment: 挂账案对应的收款不存在")
	}
	prov, ok, err := s.repo.ProviderByID(ctx, pay.ProviderID)
	if err != nil {
		return uuid.Nil, err
	}
	if !ok {
		return uuid.Nil, errors.New("payment: 挂账案对应的支付渠道不存在")
	}
	if !c.Amount.Add(pay.SurchargeAmount).Equal(pay.Amount) {
		return uuid.Nil, fmt.Errorf("payment: 挂账金额 %s 加手续费加收 %s 不等于实收 %s", c.Amount, pay.SurchargeAmount, pay.Amount)
	}
	legs := []ledgersvc.Leg{
		{Account: ledgersvc.PlatformAccount(ledgersvc.LatePaymentSuspense, ledgersvc.RefMain), Direction: ledgersvc.Debit, Amount: c.Amount},
		{Account: ledgersvc.PlatformAccount(ledgersvc.ChannelCash, prov.Code), Direction: ledgersvc.Credit, Amount: pay.Amount},
	}
	if pay.SurchargeAmount.IsPositive() {
		legs = append(legs, ledgersvc.Leg{
			Account: ledgersvc.PlatformAccount(ledgersvc.PlatformRevenue, ledgersvc.RefSurcharge), Direction: ledgersvc.Debit, Amount: pay.SurchargeAmount,
		})
	}
	txnID, err := s.ledger.Post(ctx, ledgersvc.Posting{
		Kind:       ledgersvc.KindLatePaymentRefunded,
		SourceType: ledgersvc.SourcePayment,
		SourceID:   c.PaymentID,
		Memo:       reason,
		Legs:       legs,
	})
	if err != nil {
		return uuid.Nil, err
	}
	refunded, err := s.repo.RefundLateCase(ctx, c.ID, txnID, reason)
	if err != nil {
		return uuid.Nil, err
	}
	if !refunded {
		return uuid.Nil, errors.New("payment: 挂账状态更新失败")
	}
	err = s.audit.Write(ctx, auditsvc.Event{
		Action:       "late_payment.refunded",
		ResourceType: "late_payment_case",
		ResourceID:   &c.ID,
		Data: map[string]any{
			"before_status": string(LateSuspense),
			"status":        string(LateRefunded),
			"case_kind":     c.CaseKind,
			"amount":        c.Amount.StringFixed(2),
			"user_id":       c.UserID.String(),
			"order_id":      c.OrderID.String(),
			"order_no":      c.OrderNo,
			"reason":        reason,
			"ledger_txn":    txnID.String(),
		},
	})
	if err != nil {
		return uuid.Nil, err
	}
	return txnID, nil
}

// closeLateOnRefundEvent 处理一条验过签的 payment.refunded 回调：这笔收款有还在挂账的案、且退款金额不小于实收时，
// 自动收口为渠道已原路退款（系统角色）。找不到收款、没有挂账案、案已处理、部分退款，都只记日志、不收口，
// 事件仍按「已忽略」处理——部分退款要人工判断剩下多少该怎么办。返回是否收口。
func (s *Service) closeLateOnRefundEvent(ctx context.Context, in recordInput) (bool, error) {
	pr := strings.TrimSpace(in.PaymentRef)
	if pr == "" {
		return false, nil
	}
	pay, ok, err := s.repo.PaymentByProviderRef(ctx, in.Provider.ID, pr)
	if err != nil || !ok {
		return false, err
	}
	c, ok, err := s.repo.LateCaseByPayment(ctx, pay.ID)
	if err != nil || !ok || c.Status != string(LateSuspense) {
		return false, err
	}
	if in.Amount.LessThan(pay.Amount) {
		plog.From(ctx).Warn("渠道退款金额小于实收，挂账案不自动收口，请人工核对",
			zap.String("provider", in.Provider.Code),
			zap.String("late_case", c.ID.String()),
			zap.String("refund", in.Amount.StringFixed(2)),
			zap.String("paid", pay.Amount.StringFixed(2)),
		)
		return false, nil
	}
	if _, err := s.refundLateCase(systemActorCtx(ctx), c, refundedByCallbackReason); err != nil {
		return false, err
	}
	return true, nil
}
