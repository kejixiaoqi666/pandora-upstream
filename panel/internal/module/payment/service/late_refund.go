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
// 自动收口为渠道已原路退款（系统角色），返回 true。别的情况不自动动钱（用户 11-30 定：不自动从余额扣回），
// 返回 false、事件按「已忽略」收尾，但都记 Warn、写审计 payment.refund_unhandled、进告警中心，由管理员人工核对，
// 需要时在后台调账扣回：
//   - 找不到这笔收款（通知没带流水号，或退款通知先于付款成功到达）；
//   - 收款没有挂账案：正常结清的单被渠道退款，订单与权益照旧；
//   - 挂账案已转入余额（applied）：钱已进余额，渠道又把它退了；
//   - 部分退款：剩下的怎么办要人判断。
//
// 挂账案已是 refunded（同一笔退款的重复通知）只记 Info、不提醒。
func (s *Service) closeLateOnRefundEvent(ctx context.Context, in recordInput, eventID uuid.UUID) (bool, error) {
	u := unhandledRefund{in: in, eventID: eventID}
	pr := strings.TrimSpace(in.PaymentRef)
	if pr == "" {
		u.why = "退款通知没带渠道流水号，找不到对应的收款"
		return false, s.refundUnhandled(ctx, u)
	}
	pay, ok, err := s.repo.PaymentByProviderRef(ctx, in.Provider.ID, pr)
	if err != nil {
		return false, err
	}
	if !ok {
		u.why = "找不到这笔收款（可能退款通知先于付款成功到达）"
		return false, s.refundUnhandled(ctx, u)
	}
	u.pay = &pay
	c, ok, err := s.repo.LateCaseByPayment(ctx, pay.ID)
	if err != nil {
		return false, err
	}
	if ok {
		u.lateCase = &c
	}
	switch {
	case !ok:
		u.why = "这笔收款已正常结清，渠道把它退了；订单与已开通的权益没有变动"
	case c.Status == string(LateRefunded):
		plog.From(ctx).Info("渠道重复的退款通知：挂账案已收口为原路退款",
			zap.String("provider", in.Provider.Code), zap.String("payment_id", pay.ID.String()), zap.String("late_case", c.ID.String()))
		return false, nil
	case c.Status != string(LateSuspense):
		u.why = "这笔迟到款已转入用户余额，渠道又把它退了"
	case in.Amount.LessThan(pay.Amount):
		u.why = "部分退款：退款金额小于实收，挂账案没有自动收口"
	default:
		if _, err := s.refundLateCase(systemActorCtx(ctx), c, refundedByCallbackReason); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, s.refundUnhandled(ctx, u)
}

// unhandledRefund 是一条没能自动处理的渠道退款通知：pay、lateCase 找不到时为 nil。
type unhandledRefund struct {
	in       recordInput
	eventID  uuid.UUID
	why      string
	pay      *model.Payment
	lateCase *model.LateCase
}

// refundUnhandled 给没能自动处理的退款通知记 Warn、写审计并进告警中心（同一条渠道事件只记一次，去重键带事件 id）。
// 只写渠道代号、收款与订单的 id、挂账案状态与金额，不写密钥、报文原文与邮箱。
func (s *Service) refundUnhandled(ctx context.Context, u unhandledRefund) error {
	fields := []zap.Field{
		zap.String("provider", u.in.Provider.Code),
		zap.String("payment_event", u.eventID.String()),
		zap.String("refund", u.in.Amount.StringFixed(2)),
		zap.String("reason", u.why),
	}
	data := map[string]any{
		"provider":      u.in.Provider.Code,
		"payment_event": u.eventID.String(),
		"refund_amount": u.in.Amount.StringFixed(2),
		"reason":        u.why,
	}
	detail := "渠道 " + u.in.Provider.Code + " 推来退款 " + u.in.Amount.StringFixed(2) + " 元：" + u.why + "。"
	var resID *uuid.UUID
	if p := u.pay; p != nil {
		resID = &p.ID
		fields = append(fields, zap.String("payment_id", p.ID.String()), zap.String("order_id", p.OrderID.String()),
			zap.String("paid", p.Amount.StringFixed(2)))
		data["payment_id"], data["order_id"], data["user_id"], data["paid_amount"] =
			p.ID.String(), p.OrderID.String(), p.UserID.String(), p.Amount.StringFixed(2)
		detail += "收款 " + p.ID.String() + "（实收 " + p.Amount.StringFixed(2) + " 元），订单 " + p.OrderID.String() + "，用户 " + p.UserID.String() + "。"
	}
	if c := u.lateCase; c != nil {
		fields = append(fields, zap.String("late_case", c.ID.String()), zap.String("late_status", c.Status))
		data["late_case_id"], data["late_status"], data["late_amount"] = c.ID.String(), c.Status, c.Amount.StringFixed(2)
		detail += "挂账案 " + c.ID.String() + " 状态 " + c.Status + "，金额 " + c.Amount.StringFixed(2) + " 元。"
	}
	plog.From(ctx).Warn("渠道退款通知没有自动处理，已提醒管理员人工核对", fields...)
	if err := s.audit.Write(systemActorCtx(ctx), auditsvc.Event{
		Action:       "payment.refund_unhandled",
		ResourceType: "payment",
		ResourceID:   resID,
		Data:         data,
	}); err != nil {
		return err
	}
	return s.alerts.RaisePaymentAlert(ctx, Alert{
		Key:    "payment_refund:" + u.eventID.String(),
		Title:  "渠道退款没有自动处理：" + u.why,
		Detail: detail,
		Advice: "到渠道后台核对这笔退款；用户已拿到的余额或权益要收回时，在用户详情里调账扣回或停用订阅，并写明原因。",
	})
}
