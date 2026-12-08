package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// Renew 在原订阅上续一期（续费订单、同套餐的订阅套餐卡），只许订阅套餐。
//
//	提前续费   付款时还没到期：新周期接在原到期之后，本期版本与配额不动（新周期开始时由配额滚动切到套餐当前版本）
//	回调晚到   到期前下单、到期后才回调：同样接在原到期之后
//	过期恢复   其余付款时已到期的：从付款时刻起算一整期，当场切到套餐当前版本并重建配额，写 renewal 重置日志；
//	           事件的起始状态记 expired（状态列还停在 active、过期扫描没赶上的也一样）
//
// 一次性套餐回 ErrRenewOneTime；已停用（续费窗口关了）回 ErrRenewalWindowClosed。凭据不动（链接不变）。
// 在 ctx 的事务里执行（没有就自己开），自己锁订阅行；提交后通知名单变化。
// 不按来源防重：同一笔订单或卡密调两次就续两次。防重靠调用方——订单的状态转换（paid → fulfilled，带旧状态条件）
// 或卡密兑换的唯一约束——且要在同一事务里先于这里完成。
func (s *Service) Renew(ctx context.Context, in Renewal) (RenewalResult, error) {
	if err := validatePrice(in.Price); err != nil {
		return RenewalResult{}, err
	}
	if err := validateActor(in.Actor); err != nil {
		return RenewalResult{}, err
	}
	if in.PaidAt.IsZero() {
		return RenewalResult{}, errs.Wrap(errs.Internal, errMissing("PaidAt"))
	}
	var out RenewalResult
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		lock := s.lockOwned
		if in.Reseller {
			lock = func(ctx context.Context, id uuid.UUID, owner *uuid.UUID) (model.Subscription, error) {
				return s.lockReseller(ctx, id, *owner)
			}
		}
		m, err := lock(ctx, in.SubscriptionID, &in.UserID)
		if err != nil {
			return err
		}
		if StateAt(m.Status, m.CurrentPeriodEnd, m.RenewalClosedAt, m.ActivationPending, s.clock()) == StateEnded {
			return ErrRenewalWindowClosed
		}
		plan, err := s.planOf(ctx, m.PlanID)
		if err != nil {
			return err
		}
		if plan.Kind == catalogsvc.KindOneTime {
			return ErrRenewOneTime
		}
		paidAt := in.PaidAt.UTC().Truncate(time.Microsecond)
		base, restart := RenewalBase(m.CurrentPeriodEnd, paidAt, in.OrderCreatedAt)
		if m.ActivationPending {
			// 待激活的期末是占位：一律接在占位期末之后，激活时整体平移，客户拿到的是完整的几期
			base, restart = m.CurrentPeriodEnd, false
		}
		end := PeriodEndFor(base, in.Price)
		from := m.Status
		if restart {
			from = StatusExpired
		}
		cols := snapshotCols(in.Price, m.PriceID)
		cols["current_period_end"] = end
		versionID := m.PlanVersionID
		if restart {
			cols["current_period_start"] = paidAt
			if plan.CurrentVersionID != nil {
				cols["plan_version_id"] = *plan.CurrentVersionID
				versionID = *plan.CurrentVersionID
			}
		}
		if err := s.transition(ctx, m, StatusActive, cols); err != nil {
			return err
		}
		// 续费、延期、换套餐等于重新开始用：解除系统暂停、不活跃判定从现在重新计时
		if err := s.restartInactivity(ctx, m.ID); err != nil {
			return err
		}
		if restart {
			if err := s.restartQuotas(ctx, m, versionID, paidAt, end, plan); err != nil {
				return err
			}
		}
		if err := s.writeEvent(ctx, m.ID, EventRenewed, &from, StatusActive, in.Actor, in.OrderID, map[string]any{
			"source":       in.Source,
			"restart":      restart,
			"previous_end": m.CurrentPeriodEnd,
			"period_end":   end,
		}); err != nil {
			return err
		}
		s.notifyRoster(ctx, m.ID)
		out = RenewalResult{
			SubscriptionID: m.ID,
			FromStatus:     from,
			Restarted:      restart,
			PreviousEnd:    m.CurrentPeriodEnd,
			PeriodEnd:      end,
			Permanent:      m.Permanent,
		}
		return nil
	})
	return out, err
}

// snapshotCols 是更新价格快照的列；新价格档为空时保留原来的 price_id。
func snapshotCols(p PriceSnapshot, oldPriceID *uuid.UUID) map[string]any {
	priceID := p.PriceID
	if priceID == nil {
		priceID = oldPriceID
	}
	return map[string]any{
		"price_id":                priceID,
		"snapshot_amount":         p.Amount,
		"snapshot_interval":       p.Interval,
		"snapshot_interval_count": p.IntervalCount,
	}
}

// restartQuotas 是过期恢复时的配额对齐：按版本 versionID 重建配额（清零已用与送的量、周期对齐到 start，上限按版本写回），
// 清零前的用量写 renewal 重置日志。
func (s *Service) restartQuotas(ctx context.Context, m model.Subscription, versionID uuid.UUID, start, cycleEnd time.Time, plan catalogsvc.Plan) error {
	v, err := s.versionFor(ctx, m.PlanID, versionID)
	if err != nil {
		return err
	}
	// 后台设的每期流量覆盖续费恢复后照旧生效（不清除，用户默认决定）
	v = overridesOf(m).apply(v, plan)
	before, err := s.rebuildQuotas(ctx, m, v, start, cycleEnd)
	if err != nil {
		return err
	}
	return s.logResets(ctx, m, before, ResetRenewal, nil, "")
}
