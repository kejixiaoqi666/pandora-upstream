package service

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/order/model"
	"github.com/aegispanel/aegis/internal/module/order/repo"
	paymentsvc "github.com/aegispanel/aegis/internal/module/payment/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// 后台填写原因的上限（按字符计）。
const reasonMaxRunes = 500

// errOrderExpired 是取消一张已超时的订单。
var errOrderExpired = errs.Newf(errs.Conflict, "订单已过期")

// checkReason 去首尾空白后校验最多 500 字；原因选填（用户 2026-11-10 定），没填记原因码 admin_cancelled。
func checkReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if utf8.RuneCountInString(r) > reasonMaxRunes || hasNUL(r) {
		return "", errs.Invalid(map[string]string{"reason": "原因最多 500 个字"})
	}
	if r == "" {
		return ReasonAdminCancelled, nil
	}
	return r, nil
}

// Cancel 取消待付订单并释放它占的优惠券、余额冻结与支付意图。
// 用户端只能取消自己的单，原因固定 user_cancelled；后台要带 expected_state_version，原因选填（最多 500 字，用户能看到）。
// 已取消的单重复取消回 AlreadyTerminal（先看终态、再比版本）。
func (s *Service) Cancel(ctx context.Context, in CancelInput) (CancelResult, error) {
	var reason string
	p, err := principal(ctx)
	if err != nil {
		return CancelResult{}, err
	}
	if in.Admin {
		if p, err = adminPrincipal(ctx); err != nil {
			return CancelResult{}, err
		}
		if reason, err = checkReason(in.Reason); err != nil {
			return CancelResult{}, err
		}
		if in.ExpectedStateVersion == nil {
			return CancelResult{}, errs.Invalid(map[string]string{"expected_state_version": "必填"})
		}
	} else {
		reason = ReasonUserCancelled
	}

	if !in.Admin {
		s.checkPaidBeforeCancel(ctx, in.OrderID, p.UserID)
	}

	var out CancelResult
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		var o model.Order
		var ok bool
		var err error
		if in.Admin {
			o, ok, err = s.repo.OrderByID(ctx, in.OrderID, repo.ForNoKeyUpdate)
		} else {
			o, ok, err = s.repo.OrderForUser(ctx, in.OrderID, p.UserID, repo.ForNoKeyUpdate)
		}
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotFound
		}
		switch o.Status {
		case StatusCancelled:
			out = CancelResult{Order: toRow(o), AlreadyTerminal: true}
			return nil
		case StatusExpired:
			return errOrderExpired
		case StatusPaid, StatusFulfilled:
			return ErrAlreadyPaid
		case StatusPending:
		default:
			return errs.Newf(errs.Conflict, "订单当前状态（"+o.Status+"）不能取消")
		}
		if in.Admin && *in.ExpectedStateVersion != o.StateVersion {
			return ErrStateChanged
		}
		released, err := s.releaseOrder(ctx, o, StatusCancelled, reason, EventCancel, actorFrom(p))
		if err != nil {
			return err
		}
		out = CancelResult{Order: toRow(released)}
		return nil
	})
	if err != nil {
		return CancelResult{}, err
	}
	return out, nil
}

// preCancelQueryTimeout 是用户取消前向支付渠道核对一次的时限：渠道慢或不通时不拖住取消。
const preCancelQueryTimeout = 6 * time.Second

// checkPaidBeforeCancel 用户取消待付单之前先向支付渠道查一次单（用户 2026-11-10 定，起因：用户在还开着的付款页付了款、同时点了取消，
// 钱到了订单却已取消）。渠道说已付就按回调同一条路径补记入账，订单随之结清，后面的取消事务看到已支付回「订单已支付，不能取消」。
// 没发起过支付、渠道不支持查单、查询失败或超时，都不拦取消（查单只是多一道保险，渠道故障不能让用户取消不了单）。
// payment.Query 要在事务外、不持订单锁时调，所以放在取消事务之前；订单不是本人的、不是待付状态的由后面的事务照旧处理。
func (s *Service) checkPaidBeforeCancel(ctx context.Context, orderID, userID uuid.UUID) {
	o, ok, err := s.repo.OrderForUser(ctx, orderID, userID, repo.NoLock)
	if err != nil || !ok || o.Status != StatusPending {
		return
	}
	qctx, cancel := context.WithTimeout(ctx, preCancelQueryTimeout)
	defer cancel()
	res, err := s.payments.Query(qctx, orderID)
	switch {
	case err == nil:
		if res.ChannelStatus == paymentsvc.ChannelPaid {
			plog.From(ctx).Info("取消前向渠道核对：这张单渠道已收款，按已付处理",
				zap.String("order_id", orderID.String()), zap.Bool("reconciled", res.Reconciled))
		}
	case errors.Is(err, paymentsvc.ErrNeverPaid):
	default:
		plog.From(ctx).Warn("取消前向渠道核对失败，照常取消",
			zap.String("order_id", orderID.String()), zap.Error(err))
	}
}

// CancelUserPending 注销账号时取消该用户全部待付订单：逐张释放优惠券、余额冻结并作废在途支付意图，
// 原因记 account_deleted。只给 identity 的注销调用（实现 identitysvc.OrderCanceller），在它的事务里、锁住用户行之后进来；
// 之后到的付款回调按「迟到付款」处理（挂起后入余额），不开订阅、不计佣金。ctx 须是后台登录主体。返回取消的张数。
func (s *Service) CancelUserPending(ctx context.Context, userID uuid.UUID) (int, error) {
	p, err := adminPrincipal(ctx)
	if err != nil {
		return 0, err
	}
	return s.cancelUserPending(ctx, userID, actorFrom(p))
}

// CancelUserPendingBySystem 是 CancelUserPending 的系统身份版：预留流水的操作者记 system，不要登录主体。
// 只有 identity 以系统身份注销（分销到期清理的 PurgeResellerAccount）时经注销链路调用；没有 HTTP 入口。
// ctx 由调用方去掉登录主体与来源 IP，账本、审计随之记 system。锁序、释放的东西与 CancelUserPending 完全相同。
func (s *Service) CancelUserPendingBySystem(ctx context.Context, userID uuid.UUID) (int, error) {
	return s.cancelUserPending(ctx, userID, Actor{Kind: ActorSystem})
}

func (s *Service) cancelUserPending(ctx context.Context, userID uuid.UUID, actor Actor) (int, error) {
	n := 0
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		n = 0
		orders, err := s.repo.PendingOrdersForUser(ctx, userID)
		if err != nil {
			return err
		}
		for _, o := range orders {
			if _, err := s.releaseOrder(ctx, o, StatusCancelled, ReasonAccountDeleted, EventCancel, actor); err != nil {
				return err
			}
			n++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// ExpireDue 释放已过付款期限的待付订单：先取一批候选，再每单一个事务（锁单、复核、释放）。
// 单的错误只计数并记日志，不中断这一轮；只有取候选失败才返回 error。
func (s *Service) ExpireDue(ctx context.Context, limit int) (ExpireStats, error) {
	if limit <= 0 {
		limit = ExpireBatchDefault
	}
	if limit > ExpireBatchMax {
		limit = ExpireBatchMax
	}
	now := s.clock()
	var ids []uuid.UUID
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		got, err := s.repo.ExpiryCandidates(ctx, now, limit)
		if err != nil {
			return err
		}
		ids = got
		return nil
	})
	if err != nil {
		return ExpireStats{}, err
	}
	stats := ExpireStats{Scanned: len(ids)}
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		expired, err := s.expireOne(ctx, id)
		switch {
		case err == nil && expired:
			stats.Expired++
		case err == nil, errors.Is(err, ErrStateChanged):
			stats.Skipped++
		default:
			stats.Failed++
			plog.From(ctx).Warn("订单超时释放失败", zap.String("order_id", id.String()), zap.Error(err))
		}
	}
	return stats, nil
}

// expireOne 在单独的事务里锁单、复核并释放一张超时订单；不该释放时返回 false。
// 订单正被结算或取消锁着时不等锁（SKIP LOCKED），这一轮跳过、计入 Skipped。
func (s *Service) expireOne(ctx context.Context, id uuid.UUID) (bool, error) {
	expired := false
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		o, ok, err := s.repo.OrderByID(ctx, id, repo.ForNoKeyUpdateSkipLocked)
		if err != nil {
			return err
		}
		now := s.clock()
		if !ok || o.Status != StatusPending || now.Before(o.ExpiresAt) {
			return nil
		}
		if _, err := s.releaseOrder(ctx, o, StatusExpired, ReasonExpired, EventExpire, Actor{Kind: ActorSystem}); err != nil {
			return err
		}
		expired = true
		return nil
	})
	return expired, err
}
