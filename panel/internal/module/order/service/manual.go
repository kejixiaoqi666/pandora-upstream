package service

// 后台人工开单：
//
//	落点   由管理员选（预览给出的选项之一）：renew 在那一份上开续费单，stack 在那一份上开叠加单，
//	       change 在那一份上开换套餐单（剩余价值与用户端同口径，赠送单新价算 0 元、剩余价值全额退进余额），new 另开一份
//	结算   grant 赠送（缺省，全额减免当场履约）、pending 待用户支付（低于最低额回 422）、
//	       offline 线下已收款（建单后在同一事务里经 payment.RecordOffline 结清）
//	通知   pending 开单后在同一事务里经 PendingNotifier 通知用户去付（manual_notify.go）；grant、offline 不通知
//	审计   order.manual_created，与订单同一事务：没有审计的人工单等于没人负责
//
// 人工单不用券、不用余额；不受用户端「同套餐只续不新开」与「同套餐只能有一张待付新购单」限制。
// 另开一份照用户端的可见性校验（隐藏回 404）；
// 续一期、叠加与换套餐不看可见性（续/叠加的是自己的套餐；换套餐只看目标套餐允许变更）。

import (
	"context"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 人工开单的原因是对账依据，仍然必填（后台其余原因 2026-11-10 起选填，见 cancel.go）。
const manualReasonMinRunes = 5

// checkManualReason 校验开单原因：去掉首尾空白后 5 到 500 个字（库里 CHECK 只按字节兜底）。
func checkManualReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if n := utf8.RuneCountInString(r); n < manualReasonMinRunes || n > reasonMaxRunes || hasNUL(r) {
		return "", errs.Invalid(map[string]string{
			"reason": "请写清开单原因，5 到 500 个字。这条会进审计，是日后对账的唯一依据"})
	}
	return r, nil
}

// checkSettlement 规整结算方式（空按 grant）；offline 必须带线下凭证号（去掉首尾空白，最多 128 字）。
func checkSettlement(settlement, reference string) (string, string, error) {
	switch settlement {
	case "":
		return SettlementGrant, "", nil
	case SettlementGrant, SettlementPending:
		return settlement, "", nil
	case SettlementOffline:
		ref := strings.TrimSpace(reference)
		if ref == "" || utf8.RuneCountInString(ref) > referenceMaxRunes || hasNUL(ref) {
			return "", "", errs.Invalid(map[string]string{
				"reference": "请填写线下凭证号（银行流水号、收据编号等），最多 128 字"})
		}
		return settlement, ref, nil
	case "balance":
		return "", "", errs.Invalid(map[string]string{
			"settlement": "暂不支持从余额扣除；需要时请先调账，再用赠送开单"})
	default:
		return "", "", errs.Invalid(map[string]string{"settlement": "结算方式只能是 grant、pending 或 offline"})
	}
}

// errAccountDeleted 是给已注销的账号下单、开单（与 identity 同码同文案）。
var errAccountDeleted = errs.Newf(errs.Conflict, "账号已注销")

// rejectDeleted 拒绝给已注销账号写订单。在事务里第一个调（先于锁订单、订阅等行）：identity 读时给用户行加共享锁，
// 锁序与注销（用户行 → 订单 → 订阅）一致；注销提交前进来的要等，提交后读到 deleted 回 409，不会在注销之后又冒出待付单。
func (s *Service) rejectDeleted(ctx context.Context, userID uuid.UUID) error {
	deleted, err := s.users.IsDeleted(ctx, userID)
	if err != nil {
		return err
	}
	if deleted {
		return errAccountDeleted
	}
	return nil
}

// requireUser 确认用户存在且没注销；不存在回 404，已注销回 409。
func (s *Service) requireUser(ctx context.Context, userID uuid.UUID) error {
	if err := s.rejectDeleted(ctx, userID); err != nil {
		return err
	}
	emails, err := s.users.Emails(ctx, []uuid.UUID{userID})
	if err != nil {
		return err
	}
	if _, ok := emails[userID]; !ok {
		return ErrNotFound
	}
	return nil
}

// CreateManualOrder 后台人工开单（POST /v1/orders/manual）。落点在事务里按当时的订阅重新算，选的那一项不在了回 422。
func (s *Service) CreateManualOrder(ctx context.Context, in ManualOrderInput) (Created, error) {
	p, err := adminPrincipal(ctx)
	if err != nil {
		return Created{}, err
	}
	reason, err := checkManualReason(in.Reason)
	if err != nil {
		return Created{}, err
	}
	settlement, reference, err := checkSettlement(in.Settlement, in.Reference)
	if err != nil {
		return Created{}, err
	}
	md := &manualDraft{
		Grant:     settlement == SettlementGrant,
		Offline:   settlement == SettlementOffline,
		Reason:    reason,
		CreatedBy: p.UserID,
	}
	actor := actorFrom(p)

	var created Created
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.requireUser(ctx, in.UserID); err != nil {
			return err
		}
		plans, err := s.catalog.PlansByIDs(ctx, []uuid.UUID{in.PlanID})
		if err != nil {
			return err
		}
		plan, ok := plans[in.PlanID]
		if !ok {
			return catalogsvc.ErrNotFound
		}
		us, err := s.subs.ByUser(ctx, in.UserID)
		if err != nil {
			return err
		}
		opts, _ := planPlacements(in.PlanID, plan.Kind, candidatesFrom(us), nil)
		op, err := resolvePlacement(in.Target, opts)
		if err != nil {
			return err
		}
		var o model.Order
		created, o, err = s.placeManual(ctx, in, op, md, actor)
		if err != nil {
			return err
		}
		var rec *paymentsvc.RecordResult
		if md.Offline {
			r, err := s.settleManualOffline(ctx, o, reference, reason)
			if err != nil {
				return err
			}
			rec = &r
			after, err := s.reload(ctx, o.ID)
			if err != nil {
				return err
			}
			created.Status = after.Status
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionManualCreated,
			ResourceType: ResourceOrder,
			ResourceID:   &o.ID,
			Data:         manualDigest(in, op, settlement, reason, reference, o, created, rec),
		}); err != nil {
			return err
		}
		// 开给用户去付的单要告诉他：不然他不知道有一张待付单，到期自动取消
		if settlement == SettlementPending && s.pending != nil {
			if err := s.pending.ManualPendingCreated(ctx, PendingNotice{
				UserID: o.UserID, OrderID: o.ID, PlanID: in.PlanID, OrderNo: o.OrderNo,
				Amount: o.PayableAmount, ExpiresAt: o.ExpiresAt,
			}); err != nil {
				return err
			}
		}
		return s.completeCreate(ctx, created.OrderID, func() (idemsvc.Response, error) {
			if in.Reply == nil {
				return idemsvc.Response{}, nil
			}
			return in.Reply(created)
		})
	})
	if err != nil {
		return Created{}, err
	}
	return created, nil
}

// placeManual 按选中的落点建单。renew、stack、change 先锁那份订阅，锁后再核一次它的套餐（预览之后可能已被换掉）。
func (s *Service) placeManual(ctx context.Context, in ManualOrderInput, op Placement, md *manualDraft, actor Actor) (Created, model.Order, error) {
	if op.Kind == PlacementNew {
		return s.placeManualNew(ctx, in, md, actor)
	}
	uid := in.UserID
	sub, err := s.subs.Lock(ctx, *op.SubscriptionID, &uid)
	if err != nil {
		return Created{}, model.Order{}, err
	}
	samePlan := sub.PlanID == in.PlanID
	if samePlan != (op.Kind == PlacementRenew || op.Kind == PlacementStack) {
		return Created{}, model.Order{}, errChoiceStale
	}
	priceID := in.PriceID
	if op.Kind == PlacementRenew {
		return s.placeRenewal(ctx, renewalDraft{
			Sub:     sub,
			PriceID: &priceID,
			UserID:  in.UserID,
			Manual:  md,
			Actor:   actor,
		})
	}
	if op.Kind == PlacementStack {
		return s.placeStack(ctx, stackDraft{
			Sub:     sub,
			PriceID: &priceID,
			UserID:  in.UserID,
			Manual:  md,
			Actor:   actor,
		})
	}
	return s.placeChange(ctx, changeDraft{
		Sub:     sub,
		PlanID:  in.PlanID,
		PriceID: in.PriceID,
		UserID:  in.UserID,
		AsOf:    s.clock(),
		Manual:  md,
		Actor:   actor,
	})
}

// placeManualNew 另开一份：锁套餐行（与用户端新购同序）；管理员不受限：不看可见性、用户组与「允许新购」（Manual: true）。
func (s *Service) placeManualNew(ctx context.Context, in ManualOrderInput, md *manualDraft, actor Actor) (Created, model.Order, error) {
	uid := in.UserID
	planID := in.PlanID
	offer, err := s.catalog.Offer(ctx, in.PriceID, catalogsvc.OfferRequest{
		Use:    catalogsvc.UseNew,
		UserID: &uid,
		PlanID: &planID,
		Manual: true,
		Lock:   true,
		Now:    s.clock(),
	})
	if err != nil {
		return Created{}, model.Order{}, err
	}
	item, err := newOrderItemFromOffer(offer, offer.Price)
	if err != nil {
		return Created{}, model.Order{}, err
	}
	return s.place(ctx, draft{
		Kind:         KindNew,
		UserID:       uid,
		Subtotal:     offer.Price.UnitAmount,
		CouponPlanID: &planID,
		Item:         item,
		Manual:       md,
		Actor:        actor,
	})
}

// settleManualOffline 在建单事务里按线下渠道结清人工单（与标记已支付同一条入账路径）。应付为 0 的单 place 已在建单前拒掉；
// 没有入账就整笔回滚。
func (s *Service) settleManualOffline(ctx context.Context, o model.Order, reference, reason string) (paymentsvc.RecordResult, error) {
	rec, err := s.payments.RecordOffline(ctx, paymentsvc.OfflineInput{
		OrderID:   o.ID,
		OrderNo:   o.OrderNo,
		UserID:    o.UserID,
		Amount:    o.PayableAmount,
		Reference: reference,
		Reason:    reason,
	})
	if err != nil {
		return paymentsvc.RecordResult{}, err
	}
	if rec.QuarantineKind != "" {
		return paymentsvc.RecordResult{}, errs.Newf(errs.Conflict, "线下收款没有结清这张单，已整笔撤销，请刷新后重试")
	}
	if !rec.Processed || rec.AlreadyHandled || rec.PaymentID == uuid.Nil {
		return paymentsvc.RecordResult{}, errors.New("order: 人工单线下收款没有入账")
	}
	return rec, nil
}

// manualDigest 是 order.manual_created 的审计内容。
func manualDigest(in ManualOrderInput, op Placement, settlement, reason, reference string,
	o model.Order, c Created, rec *paymentsvc.RecordResult) map[string]any {
	d := map[string]any{
		"order_no":   o.OrderNo,
		"user_id":    in.UserID.String(),
		"plan_id":    in.PlanID.String(),
		"price_id":   in.PriceID.String(),
		"placement":  op.Kind,
		"reason":     reason,
		"status":     c.Status,
		"settlement": settlement,
		"subtotal":   o.SubtotalAmount.StringFixed(2),
		"granted":    o.DiscountAmount.StringFixed(2),
		"total":      o.TotalAmount.StringFixed(2),
	}
	if op.SubscriptionID != nil {
		d["subscription_id"] = op.SubscriptionID.String()
	}
	if c.Change != nil {
		d["direction"] = changeAuditData(o, o.TotalAmount)["direction"]
		d["proration_credit"] = c.Change.ProrationCredit.StringFixed(2)
		d["balance_refund"] = c.Change.BalanceRefund.StringFixed(2)
	}
	if rec != nil {
		d["reference"] = reference
		d["amount"] = o.PayableAmount.StringFixed(2)
		d["payment_id"] = rec.PaymentID.String()
	}
	return d
}
