package service

import (
	"context"
	"errors"
	"fmt"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	"github.com/aegispanel/aegis/internal/module/order/repo"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// placeOrder 插订单行、预留行（state held，expires_at = o.ExpiresAt，held_at = 现在）与一条 reserve 流水（from nil → held）。
// o.ID 为 uuid.Nil 时由库生成并回填。
//
// 唯一冲突怎么区分：repo 只把唯一冲突翻成一个哨兵（约束名其实取得到，见 db.ConstraintErrors 的 ByName，这里还没按名分），所以按订单种类判断。orders 上现在有三个唯一约束：
// 订单号（随机段碰撞，概率极低）、orders_one_open_subscription_change（renewal、upgrade、stack）与 orders_one_open_traffic_reset（traffic_reset）。
// 续费、换套餐、叠加撞了按「已有未完成的续费或变更单」回 ErrOpenChange（订单号碰撞也会落到这里，概率可以忽略）；重置单撞了回 errOpenReset；
// 其余种类只可能是订单号碰撞，回内部错误，用户重试即可（事务已作废，不能在同一事务里换号重插）。
func (s *Service) placeOrder(ctx context.Context, o *model.Order, actor Actor) (model.Reservation, error) {
	if err := s.repo.CreateOrder(ctx, o); err != nil {
		if repo.IsDuplicate(err) {
			if o.Kind == KindRenewal || o.Kind == KindUpgrade || o.Kind == KindStack {
				return model.Reservation{}, ErrOpenChange
			}
			if o.Kind == KindTrafficReset {
				return model.Reservation{}, errOpenReset
			}
			if o.Kind == KindBoost {
				return model.Reservation{}, errOpenBoost
			}
			return model.Reservation{}, errs.Wrap(errs.Internal, fmt.Errorf("order: 订单号碰撞 %s: %w", o.OrderNo, err))
		}
		return model.Reservation{}, err
	}
	s.orderChanged(ctx, realtime.OpInsert, *o)
	now := s.clock()
	res := model.Reservation{
		OrderID:   o.ID,
		UserID:    o.UserID,
		State:     ReservationHeld,
		ExpiresAt: o.ExpiresAt,
		HeldAt:    now,
	}
	if err := s.repo.CreateReservation(ctx, &res); err != nil {
		return model.Reservation{}, err
	}
	ev := model.ReservationEvent{
		ReservationID: res.ID,
		OrderID:       o.ID,
		FromState:     nil,
		ToState:       ReservationHeld,
		EventKind:     EventReserve,
		ActorKind:     actor.Kind,
		ActorID:       actor.ID,
		OccurredAt:    now,
	}
	if err := s.repo.InsertReservationEvent(ctx, &ev); err != nil {
		return model.Reservation{}, err
	}
	return res, nil
}

// captureReservation 确认占用：锁预留行（repo.ReservationByOrder ForNoKeyUpdate），UpdateReservation held→captured（false 回 ErrStateChanged），
// 写 capture 流水；订单有券（o.CouponID != nil）时 promo.Capture(o.ID)。余额不在这里处理（由调用方按情况 PostOrderPaid / CaptureFromBalance）。
func (s *Service) captureReservation(ctx context.Context, o model.Order, actor Actor) error {
	res, ok, err := s.repo.ReservationByOrder(ctx, o.ID, repo.ForNoKeyUpdate)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("order: 订单预留不存在")
	}
	now := s.clock()
	updated, err := s.repo.UpdateReservation(ctx, res.ID, ReservationHeld, ReservationCaptured, now, nil)
	if err != nil {
		return err
	}
	if !updated {
		return ErrStateChanged
	}
	ev := model.ReservationEvent{
		ReservationID: res.ID,
		OrderID:       o.ID,
		FromState:     strPtr(ReservationHeld),
		ToState:       ReservationCaptured,
		EventKind:     EventCapture,
		ActorKind:     actor.Kind,
		ActorID:       actor.ID,
		OccurredAt:    now,
	}
	if err := s.repo.InsertReservationEvent(ctx, &ev); err != nil {
		return err
	}

	if o.CouponID != nil {
		if err := s.promo.Capture(ctx, o.ID); err != nil {
			return err
		}
	}
	return nil
}

// releaseOrder 取消或超时释放。调用方已锁住订单行且 o.Status == StatusPending（不满足回 ErrStateChanged）。
// to 是 StatusCancelled 或 StatusExpired，event 是 EventCancel 或 EventExpire，reason 写进预留 release_reason 与订单 cancel_reason。
func (s *Service) releaseOrder(ctx context.Context, o model.Order, to, reason, event string, actor Actor) (model.Order, error) {
	return s.releaseOrderWith(ctx, o, to, reason, event, actor, nil)
}

// releaseOrderWith 同 releaseOrder；beforeHold 非 nil 时在释放预留与券之后、释放余额冻结之前调用（归档套餐的迟到付款在这里挂账并转余额，
// 见 CloseArchivedOrder），它出错整笔回滚。
func (s *Service) releaseOrderWith(ctx context.Context, o model.Order, to, reason, event string, actor Actor,
	beforeHold func(ctx context.Context) error) (model.Order, error) {
	// 在释放预留、券与冻结之前先按转换表判：待付才能取消或超时
	if !CanTransition(o.Status, to) {
		return model.Order{}, ErrStateChanged
	}

	res, ok, err := s.repo.ReservationByOrder(ctx, o.ID, repo.ForNoKeyUpdate)
	if err != nil {
		return model.Order{}, err
	}
	if !ok {
		return model.Order{}, fmt.Errorf("order: 订单预留不存在")
	}
	if res.State != ReservationHeld {
		return model.Order{}, ErrStateChanged
	}

	now := s.clock()
	reasonPtr := &reason
	updated, err := s.repo.UpdateReservation(ctx, res.ID, ReservationHeld, ReservationReleased, now, reasonPtr)
	if err != nil {
		return model.Order{}, err
	}
	if !updated {
		return model.Order{}, ErrStateChanged
	}
	ev := model.ReservationEvent{
		ReservationID: res.ID,
		OrderID:       o.ID,
		FromState:     strPtr(ReservationHeld),
		ToState:       ReservationReleased,
		EventKind:     event,
		ActorKind:     actor.Kind,
		ActorID:       actor.ID,
		Reason:        reasonPtr,
		OccurredAt:    now,
	}
	if err := s.repo.InsertReservationEvent(ctx, &ev); err != nil {
		return model.Order{}, err
	}

	if o.CouponID != nil {
		if err := s.promo.Release(ctx, o.ID, reason); err != nil {
			return model.Order{}, err
		}
	}
	if beforeHold != nil {
		if err := beforeHold(ctx); err != nil {
			return model.Order{}, err
		}
	}
	if o.BalanceApplied.IsPositive() {
		memo := reason
		released, err := s.ledger.ReleaseOrderHold(ctx, o.ID, memo)
		if err != nil {
			return model.Order{}, err
		}
		// 订单记了余额抵扣，冻结却不在 held：账与单对不上，不静默放过（与 promo.Release 回 ErrNotHeld 同样严格）
		if !released {
			return model.Order{}, fmt.Errorf("order: 订单 %s 有余额抵扣但没有可释放的冻结", o.ID)
		}
	}

	intentTo := paymentsvc.IntentCancelled
	if to == StatusExpired {
		intentTo = paymentsvc.IntentExpired
	}
	if _, err := s.payments.CloseOrderIntents(ctx, o.ID, intentTo); err != nil {
		return model.Order{}, err
	}

	// 超时只写 status 与 expired_at，不写 cancel_reason（后台只要 cancel_reason 非空就显示「取消原因」）。
	// 超时原因只记在预留的 release_reason、预留流水与审计里。
	cols := map[string]any{}
	if to == StatusCancelled {
		cols["cancelled_at"] = now
		cols["cancel_reason"] = reason
	} else {
		cols["expired_at"] = now
	}
	if err := s.moveOrder(ctx, o, to, cols); err != nil {
		return model.Order{}, err
	}
	s.orderChanged(ctx, realtime.OpUpdate, o)

	action := ActionOrderCancelled
	if to == StatusExpired {
		action = ActionOrderExpired
	}
	data := map[string]any{
		"order_no": o.OrderNo,
		"reason":   reason,
	}
	if err := s.audit.Write(ctx, auditsvc.Event{
		Action:       action,
		ResourceType: ResourceOrder,
		ResourceID:   &o.ID,
		Data:         data,
	}); err != nil {
		return model.Order{}, err
	}

	if err := s.emitOrderCancelled(ctx, o, to, reason); err != nil {
		return model.Order{}, err
	}

	out, found, err := s.repo.OrderByID(ctx, o.ID, repo.NoLock)
	if err != nil {
		return model.Order{}, err
	}
	if !found {
		return model.Order{}, errors.New("order: 释放后订单不存在")
	}
	return out, nil
}

func strPtr(s string) *string { return &s }
