package service

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/order/model"
	"github.com/aegispanel/aegis/internal/module/order/repo"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/money"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
)

// Pay 用户端发起支付：在事务里锁住自己的待付订单、核对可付，由 payment 占住支付意图（或复用在途的）；提交后再在事务外去渠道建单（渠道可能联网，不能占着库连接和订单锁）。
func (s *Service) Pay(ctx context.Context, in PayInput) (paymentsvc.IntentResult, error) {
	userID, err := customerUser(ctx)
	if err != nil {
		return paymentsvc.IntentResult{}, err
	}
	return s.pay(ctx, in, func(ctx context.Context, lock repo.Lock) (model.Order, bool, error) {
		return s.repo.OrderForUser(ctx, in.OrderID, userID, lock)
	}, false)
}

// pay 是发起支付的公共部分：load 按调用方的归属口径读订单（用户端读本人的、分站读分销商名下的分站单）；
// trustedReturn 为真时回跳地址是调用方自己拼的（分站），交 payment 原样用。
func (s *Service) pay(ctx context.Context, in PayInput, load func(context.Context, repo.Lock) (model.Order, bool, error), trustedReturn bool) (paymentsvc.IntentResult, error) {
	for field, v := range map[string]string{"provider": in.Provider, "method": in.Method, "return_url": in.ReturnURL} {
		if err := rejectNUL(field, v); err != nil {
			return paymentsvc.IntentResult{}, err
		}
	}
	var expected *decimal.Decimal
	if in.ExpectedTotalCents != nil {
		total := money.FromCents(*in.ExpectedTotalCents)
		expected = &total
	}
	if in.ReplaceIntentID != uuid.Nil {
		// 查单可能补记付款，须在锁订单之前核对归属并查原单。
		o, ok, err := load(ctx, repo.NoLock)
		if err != nil {
			return paymentsvc.IntentResult{}, err
		}
		if !ok {
			return paymentsvc.IntentResult{}, ErrNotFound
		}
		if o.Status != StatusPending {
			return paymentsvc.IntentResult{}, ErrNotPayable
		}
		result, err := s.payments.Query(ctx, in.OrderID)
		if err == nil && result.ChannelStatus == paymentsvc.ChannelPaid {
			return paymentsvc.IntentResult{}, ErrNotPayable
		}
		// 渠道没有原单（客户没打开收银台）与未付一样放行换线路（xiaobai 12-25 定）；查单出错、状态不明一律拒绝。
		unpaid := result.ChannelStatus == paymentsvc.ChannelUnpaid || result.ChannelStatus == paymentsvc.ChannelNotFound
		if err != nil || result.Unverified || result.IntentID != in.ReplaceIntentID || !unpaid {
			return paymentsvc.IntentResult{}, errs.New(errs.PaymentUnverified)
		}
	}
	var draft paymentsvc.IntentDraft
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		o, ok, err := load(ctx, repo.ForNoKeyUpdate)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		if o.Status != StatusPending {
			return ErrNotPayable
		}
		if !o.PayableAmount.IsPositive() {
			return ErrNoExternalPayment
		}
		if !s.clock().Before(o.ExpiresAt) {
			return ErrPaymentLapsed
		}
		// 套餐归档后，归档前下的待付单不让再发起付款（用户 2026-10-16 定）；已建好的在途意图照旧，付了由结算转余额
		if planOrder(o.Kind) {
			it, err := s.onlyItem(ctx, o)
			if err != nil {
				return err
			}
			archived, err := s.productArchivedFor(ctx, it)
			if err != nil {
				return err
			}
			if archived {
				return ErrPlanRetired
			}
		}
		title, err := s.payTitle(ctx, o)
		if err != nil {
			return err
		}
		expires := o.ExpiresAt
		draft, err = s.payments.BeginIntent(ctx, paymentsvc.CreateIntentInput{
			ExpectedTotal: expected, ReplaceIntentID: in.ReplaceIntentID,
			OrderID:          o.ID,
			OrderNo:          o.OrderNo,
			UserID:           o.UserID,
			Amount:           o.PayableAmount,
			ProviderCode:     in.Provider,
			Method:           in.Method,
			Title:            title,
			ReturnURL:        in.ReturnURL,
			ReturnURLTrusted: trustedReturn,
			ClientIP:         reqmeta.From(ctx).IP,
			ExpiresAt:        &expires,
		})
		return err
	})
	if err != nil {
		return paymentsvc.IntentResult{}, err
	}
	return s.payments.CompleteIntent(ctx, draft)
}

// payTitle 取收银台商品名：首条订单行的快照名；没有订单行的是充值单，用「余额充值」（与订单列表同名）。
func (s *Service) payTitle(ctx context.Context, o model.Order) (string, error) {
	items, err := s.repo.ItemsByOrders(ctx, []uuid.UUID{o.ID})
	if err != nil {
		return "", err
	}
	if len(items) > 0 && items[0].SnapshotName != "" {
		return items[0].SnapshotName, nil
	}
	return topupItemName, nil
}

// Query 用户端主动查单（订单须是本人的）。payment.Query 要在事务外、不持订单锁时调。
func (s *Service) Query(ctx context.Context, orderID uuid.UUID) (QueryResult, error) {
	userID, err := customerUser(ctx)
	if err != nil {
		return QueryResult{}, err
	}
	_, ok, err := s.repo.OrderForUser(ctx, orderID, userID, repo.NoLock)
	if err != nil {
		return QueryResult{}, err
	}
	if !ok {
		return QueryResult{}, ErrNotFound
	}
	return s.query(ctx, orderID)
}

// AdminQuery 后台主动查单（payment 自己给后台查单写审计）。
func (s *Service) AdminQuery(ctx context.Context, orderID uuid.UUID) (QueryResult, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return QueryResult{}, err
	}
	_, ok, err := s.repo.OrderByID(ctx, orderID, repo.NoLock)
	if err != nil {
		return QueryResult{}, err
	}
	if !ok {
		return QueryResult{}, ErrNotFound
	}
	return s.query(ctx, orderID)
}

// query 在事务外调 payment.Query，再读一次订单补上最新状态。
func (s *Service) query(ctx context.Context, orderID uuid.UUID) (QueryResult, error) {
	res, err := s.payments.Query(ctx, orderID)
	if err != nil {
		return QueryResult{}, err
	}
	o, ok, err := s.repo.OrderByID(ctx, orderID, repo.NoLock)
	if err != nil {
		return QueryResult{}, err
	}
	if !ok {
		return QueryResult{}, ErrNotFound
	}
	out := QueryResult{
		OrderID:         o.ID,
		OrderNo:         o.OrderNo,
		ProviderCode:    res.ProviderCode,
		ChannelStatus:   string(res.ChannelStatus),
		Reconciled:      res.Reconciled,
		AlreadyRecorded: res.AlreadyRecorded,
		OrderStatus:     o.Status,
	}
	if res.QuarantineKind != "" {
		k := string(res.QuarantineKind)
		out.QuarantineKind = &k
	}
	return out, nil
}

// MarkPaid 后台标记已支付（线下收款）：经 payment.RecordOffline 入账，金额核对与履约由本模块的 Settler 在同一事务里完成。
// 不先锁订单：Settler 会锁，先锁会与回调的锁序相反。订单不可付时 payment 回 409，不开挂账。
func (s *Service) MarkPaid(ctx context.Context, in MarkPaidInput) (MarkPaidResult, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return MarkPaidResult{}, err
	}
	reason, err := checkReason(in.Reason)
	if err != nil {
		return MarkPaidResult{}, err
	}
	reference := strings.TrimSpace(in.Reference)

	var out MarkPaidResult
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		o, ok, err := s.repo.OrderByID(ctx, in.OrderID, repo.NoLock)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		if o.Status != StatusPending {
			return errs.Newf(errs.Conflict, "只有待支付的订单可以标记为已支付，当前状态："+o.Status)
		}
		if !o.PayableAmount.IsPositive() {
			return ErrMarkPaidZero
		}
		rec, err := s.payments.RecordOffline(ctx, paymentsvc.OfflineInput{
			OrderID:   o.ID,
			OrderNo:   o.OrderNo,
			UserID:    o.UserID,
			Amount:    o.PayableAmount,
			Reference: reference,
			Reason:    reason,
		})
		if err != nil {
			return err
		}
		after, err := s.reload(ctx, o.ID)
		if err != nil {
			return err
		}
		out = MarkPaidResult{
			Processed:      rec.Processed,
			AlreadyHandled: rec.AlreadyHandled,
			PaymentID:      nonNil(rec.PaymentID),
			SubscriptionID: after.SubscriptionID,
			LedgerTxnID:    nonNil(rec.LedgerTxnID),
		}
		data := map[string]any{
			"order_no":  o.OrderNo,
			"amount":    o.PayableAmount.StringFixed(2),
			"reference": reference,
			"reason":    reason,
		}
		if out.PaymentID != nil {
			data["payment_id"] = out.PaymentID.String()
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action:       ActionOrderMarkedPaid,
			ResourceType: ResourceOrder,
			ResourceID:   &o.ID,
			Data:         data,
		})
	})
	if err != nil {
		return MarkPaidResult{}, err
	}
	return out, nil
}

// nonNil 把零值 uuid 变成 nil。
func nonNil(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}
