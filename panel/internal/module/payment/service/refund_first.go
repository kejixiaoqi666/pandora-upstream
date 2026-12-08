package service

// 退款通知先于付款成功到达（用户 2026-12-08 定，PR #196 第 2 批审查之后）：渠道把通知发乱了顺序，先说「退了」、后说「付了」。
// 后到的成功回调照常记收款（钱确实经过了渠道），但不结算：不开通、不返佣、不记订单收入，订单由 order 关成取消
// （cancel_reason = payment_refunded），钱进挂账案 refund_before_success。
//   - 此前任一条退款事件报的金额不小于这笔实收：全额退了，系统当场把挂账收口为原路退款（与挂账后再收到全额退款同一条路）。
//   - 部分退款，或退款金额不明（事件没记金额）：挂账留着，进告警中心，等后台在「待处理到账」里核对后转入余额或标记原路退款。
// 与同流水号的退款通知按 LockPaymentKey 串行（两边都在插完事件后拿这把锁），谁先提交另一边就看得见谁。

import (
	"context"
	"errors"
	"strings"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/payment/model"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// refundFirstClosedReason 是全额退款当场收口时写进挂账案与冲销分录的原因（库里要求 5 字以上）。
const refundFirstClosedReason = "渠道先通知全额退款、后通知付款成功：不开通，按原路退款收口"

// refundBeforeSuccess 在收款行已插入、结算之前调：同流水号没有验签通过的退款事件时回 handled=false，照常结算。
func (s *Service) refundBeforeSuccess(ctx context.Context, evID uuid.UUID, in recordInput,
	haveIntent bool, intent model.Intent, orderID, userID uuid.UUID, orderNo string, paymentID uuid.UUID, surcharge decimal.Decimal) (RecordResult, bool, error) {

	pr := strings.TrimSpace(in.PaymentRef)
	refunds, err := s.repo.VerifiedRefundAmounts(ctx, in.Provider.ID, pr)
	if err != nil || len(refunds) == 0 {
		return RecordResult{}, false, err
	}
	refunded, full := refundCoverage(refunds, in.Amount)

	var result RecordResult
	var lateCase model.LateCase
	err = s.settler.CloseRefundedOrder(ctx, orderID, func(ctx context.Context, orderStatus string) error {
		npe := &NotPayableError{Kind: CaseRefundBeforeSuccess, Manual: true, OrderStatus: orderStatus}
		res, late, err := s.quarantine(ctx, evID, in, npe, haveIntent, intent, orderID, userID, orderNo, paymentID, surcharge)
		if err != nil {
			return err
		}
		result, lateCase = res, late
		if full {
			_, err = s.refundLateCase(systemActorCtx(ctx), late, refundFirstClosedReason)
		}
		return err
	})
	if err != nil {
		return RecordResult{}, false, err
	}
	if !result.Processed {
		return RecordResult{}, false, errors.New("payment: 退款先到的付款没有入账")
	}

	data := map[string]any{
		"payment_id":   paymentID.String(),
		"late_case_id": lateCase.ID.String(),
		"provider":     in.Provider.Code,
		"out_trade_no": strings.TrimSpace(in.OutTradeNo),
		"amount":       in.Amount.StringFixed(2),
		"refunded":     refundedText(refunded),
		"closed":       full,
	}
	oid := orderID
	if err := s.audit.Write(systemActorCtx(ctx), auditsvc.Event{
		Action: "payment.succeeded_after_refund", ResourceType: "order", ResourceID: &oid, Data: data,
	}); err != nil {
		return RecordResult{}, false, err
	}
	plog.From(ctx).Warn("退款通知先于付款成功到达：没有开通，款项进待处理到账",
		zap.String("provider", in.Provider.Code), zap.String("order_id", orderID.String()),
		zap.String("payment_id", paymentID.String()), zap.Bool("closed", full))
	if full {
		return result, true, nil
	}
	if err := s.alerts.RaisePaymentAlert(ctx, Alert{
		Key:   "payment_refund_first:" + evID.String(),
		Title: "退款通知先于付款成功到达：款项待核对",
		Detail: "订单 " + orderNo + "（" + orderID.String() + "）的付款成功通知晚于退款通知到达，没有开通。实收 " +
			in.Amount.StringFixed(2) + " 元，渠道此前报的退款 " + refundedText(refunded) + "。款项已记进待处理到账（挂账案 " +
			lateCase.ID.String() + "）。",
		Advice: "到渠道后台核对这笔订单实际退了多少：已全额退回的，在「订单 › 待处理到账」里标记原路退款；没退的部分转入用户余额，或在渠道后台退回后标记原路退款。",
	}); err != nil {
		return RecordResult{}, false, err
	}
	return result, true, nil
}

// refundCoverage 汇总此前退款事件报的金额：refunded 是其中最大的一笔（都没记金额时为 nil）；任一笔不小于实收即算全额退款。
// 同一笔付款的多条退款事件按「同一次退款的重发或状态变化」看，取最大、不相加：相加可能把一次全额退款算成两倍，
// 而少算只会让案留在挂账等人核对，不会多退。
func refundCoverage(refunds []*decimal.Decimal, paid decimal.Decimal) (*decimal.Decimal, bool) {
	var most *decimal.Decimal
	for _, r := range refunds {
		if r != nil && (most == nil || r.GreaterThan(*most)) {
			most = r
		}
	}
	return most, most != nil && most.GreaterThanOrEqual(paid)
}

func refundedText(refunded *decimal.Decimal) string {
	if refunded == nil {
		return "金额不明"
	}
	return refunded.StringFixed(2) + " 元"
}
