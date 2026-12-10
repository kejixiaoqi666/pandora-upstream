package service

// 本文件实现后台在一份订阅上设的长期覆盖（迁移 00135，用户 2026-11-10「后台用户订阅随意调整」第 2 步）：
//
//	流量  订阅套餐的流量主行（cycle，按月重置的套餐是 month 行）每期上限，字节或不限；一次性套餐的总量不清零，不需要覆盖，直接改流量上限
//	限速  节点名单下发的限速（kbps，0 = 不限），一次性与订阅套餐都可设
//
// 都空 = 跟随套餐版本。生效的地方只有一处口径 Overrides.apply：配额滚进新周期（quota_roll.go，候选行自带覆盖列）、
// 过期救回与同形状换套餐重建配额、用户端与后台的用量展示、节点名单（ServingSubscription.ThrottleOverride）。
// 续费不清除（用户默认决定），管理员手动清除；用户换成不同类型 / 流量重置方式的套餐时流量覆盖随形状失效（plan_change.go）。
// 用户端只看到生效值，不显示任何「调整过」的字样。

import (
	"context"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// 覆盖的审计动作与取值范围（与迁移 00135 的 CHECK 一致）。
const (
	ActionTrafficOverrideChanged = "subscription.traffic_override_changed"
	ActionSpeedOverrideChanged   = "subscription.speed_override_changed"

	maxThrottleOverrideKbps = 10_000_000
)

// 流量覆盖的三种取法（后台接口的 mode）。
const (
	TrafficFollowPlan = "plan"
	TrafficLimit      = "limit"
	TrafficUnlimited  = "unlimited"
)

// Overrides 是一份订阅上的长期覆盖；零值 = 都跟随套餐。
type Overrides struct {
	// TrafficSet 为真时流量主行每期上限按 TrafficLimit（nil = 不限），否则跟随套餐版本
	TrafficSet   bool
	TrafficLimit *int64
	// Throttle 是限速覆盖：nil 跟随套餐版本，0 不限速
	Throttle *int
}

// overridesOf 从订阅行读覆盖。
func overridesOf(m model.Subscription) Overrides {
	return Overrides{
		TrafficSet:   m.TrafficUnlimitedOverride || m.TrafficLimitOverride != nil,
		TrafficLimit: m.TrafficLimitOverride,
		Throttle:     m.ThrottleKbpsOverride,
	}
}

// trafficCols 是写回订阅行的两列。
func (o Overrides) trafficCols() map[string]any {
	return map[string]any{
		"traffic_limit_override":     o.trafficLimitCol(),
		"traffic_unlimited_override": o.TrafficSet && o.TrafficLimit == nil,
	}
}

func (o Overrides) trafficLimitCol() *int64 {
	if !o.TrafficSet {
		return nil
	}
	return o.TrafficLimit
}

// throttle 把覆盖换成版本限速的形状（nil = 不限）；没覆盖回 v 的值。
func (o Overrides) throttle(v *int) *int {
	if o.Throttle == nil {
		return v
	}
	if *o.Throttle == 0 {
		return nil
	}
	n := *o.Throttle
	return &n
}

// apply 返回套上覆盖之后的版本副本：先按套餐改正流量周期（withPlanTraffic），流量覆盖只改订阅套餐流量主行的定义
// （版本里没有这行就不加：没有流量配额行的订阅不能设流量覆盖，见 AdminSetTrafficOverride），限速覆盖改 ThrottleKbps。
func (o Overrides) apply(v catalogsvc.Version, plan catalogsvc.Plan) catalogsvc.Version {
	v = withPlanTraffic(v, plan)
	if o.TrafficSet && plan.Kind == catalogsvc.KindSubscription {
		main := trafficPeriod(plan)
		for i := range v.Quotas {
			if v.Quotas[i].Metric == MetricTraffic && v.Quotas[i].Period == main {
				v.Quotas[i].Limit = o.TrafficLimit
			}
		}
	}
	v.ThrottleKbps = o.throttle(v.ThrottleKbps)
	return v
}

// trafficOverrideInput 校验后台给的流量覆盖：mode 是 plan / limit / unlimited，limit 只在 limit 时给（0–10 TiB）。
func trafficOverrideInput(mode string, limit *int64) (Overrides, error) {
	switch mode {
	case TrafficFollowPlan, TrafficUnlimited:
		if limit != nil {
			return Overrides{}, errs.Invalid(map[string]string{"limit_bytes": "跟随套餐或不限时不填流量"})
		}
		return Overrides{TrafficSet: mode == TrafficUnlimited}, nil
	case TrafficLimit:
		if limit == nil || *limit < 0 || *limit > maxQuotaLimitBytes {
			return Overrides{}, errs.Invalid(map[string]string{"limit_bytes": "每期流量须在 0 到 10 TiB 之间"})
		}
		n := *limit
		return Overrides{TrafficSet: true, TrafficLimit: &n}, nil
	}
	return Overrides{}, errs.Invalid(map[string]string{"mode": "流量覆盖方式不合法"})
}

// AdminSetTrafficOverride 设或清一份订阅的每期流量覆盖，本期主行的上限当场改成新的生效值（覆盖值，清除时是套餐版本的定义），
// 之后每个新周期滚动照它写。只给订阅套餐（一次性的总量不清零，用「改流量上限」）；已停用的 409。
// 写订阅事件 quota_limit_set（本期上限变了）与审计（覆盖与本期上限的前后值）；没有变化不写。
func (s *Service) AdminSetTrafficOverride(ctx context.Context, subID uuid.UUID, mode string, limit *int64) error {
	p, err := adminPrincipal(ctx)
	if err != nil {
		return err
	}
	next, err := trafficOverrideInput(mode, limit)
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.lockForAdmin(ctx, subID)
		if err != nil {
			return err
		}
		if StateAt(m.Status, m.CurrentPeriodEnd, m.RenewalClosedAt, m.ActivationPending, s.clock()) == StateEnded {
			return ErrAdminPlanEnded
		}
		plan, err := s.planOf(ctx, m.PlanID)
		if err != nil {
			return err
		}
		if plan.Kind != catalogsvc.KindSubscription {
			return errs.Invalid(map[string]string{"mode": "一次性套餐的流量是总量、不按期清零，请用「改流量上限」"})
		}
		v, err := s.versionFor(ctx, m.PlanID, m.PlanVersionID)
		if err != nil {
			return err
		}
		prev := overridesOf(m)
		if prev.TrafficSet == next.TrafficSet && eqPtr(prev.TrafficLimit, next.TrafficLimit) {
			return nil
		}
		main := trafficPeriod(plan)
		quotas, err := s.repo.QuotasBySubscriptions(ctx, []uuid.UUID{m.ID}, true)
		if err != nil {
			return subErr(err)
		}
		var row *model.QuotaBalance
		for i := range quotas {
			if quotas[i].Metric == MetricTraffic && quotas[i].Period == main {
				row = &quotas[i]
				break
			}
		}
		if row == nil {
			return errs.Invalid(map[string]string{"mode": "这一份的套餐没有流量配额，不能设每期流量"})
		}
		// 新的生效值：覆盖值，清除时是锁定版本的定义（版本里没有这行定义时按不限）
		def, _ := quotaDef(next.apply(v, plan), MetricTraffic, main)
		ok, err := s.repo.UpdateSubscription(ctx, m.ID, m.Status, next.trafficCols())
		if err != nil {
			return subErr(err)
		}
		if !ok {
			return ErrStateChanged
		}
		if !eqPtr(row.LimitValue, def.Limit) {
			if err := s.repo.UpdateQuota(ctx, row.ID, map[string]any{"limit_value": def.Limit}); err != nil {
				return subErr(err)
			}
			from := m.Status
			if err := s.writeEvent(ctx, m.ID, EventQuotaLimitSet, &from, m.Status, actorFrom(p), nil, map[string]any{
				"metric": MetricTraffic,
				"period": main,
				"before": row.LimitValue,
				"after":  def.Limit,
				"source": "traffic_override",
			}); err != nil {
				return err
			}
		}
		s.rtChanged(ctx, tableSubscriptions, realtime.OpUpdate, m.ID, m.UserID)
		s.notifyRoster(ctx, m.ID)
		return s.writeAudit(ctx, ActionTrafficOverrideChanged, m.ID, map[string]any{
			"user_id":             m.UserID.String(),
			"before":              trafficModeOf(prev),
			"after":               trafficModeOf(next),
			"limit_bytes_before":  prev.trafficLimitCol(),
			"limit_bytes_after":   next.trafficLimitCol(),
			"period_limit_before": row.LimitValue,
			"period_limit_after":  def.Limit,
		})
	})
}

// trafficModeOf 是流量覆盖的方式（审计里写它，读得懂 limit_bytes 为 null 是不限还是跟随套餐）。
func trafficModeOf(o Overrides) string {
	switch {
	case !o.TrafficSet:
		return TrafficFollowPlan
	case o.TrafficLimit == nil:
		return TrafficUnlimited
	}
	return TrafficLimit
}

// AdminSetSpeedOverride 设或清一份订阅的限速覆盖：nil 跟随套餐版本，0 不限速，最大 10000000 kbps；节点名单立即按新值下发。
// 已停用的 409；没有变化不写审计。
func (s *Service) AdminSetSpeedOverride(ctx context.Context, subID uuid.UUID, kbps *int) error {
	_, err := s.setSpeedOverride(ctx, subID, kbps, nil, false)
	return err
}

// CompareAndSetSpeedOverride 同 AdminSetSpeedOverride，但只在订阅当前的限速覆盖仍等于 expect 时才改（与改值同一把行锁），
// 返回是否改了；当前值已被别人改过时什么都不做、回 false。给自动限速与恢复用：不覆盖管理员在这期间改的值。
func (s *Service) CompareAndSetSpeedOverride(ctx context.Context, subID uuid.UUID, expect, kbps *int) (bool, error) {
	return s.setSpeedOverride(ctx, subID, kbps, expect, true)
}

func (s *Service) setSpeedOverride(ctx context.Context, subID uuid.UUID, kbps, expect *int, compare bool) (bool, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return false, err
	}
	if kbps != nil && (*kbps < 0 || *kbps > maxThrottleOverrideKbps) {
		return false, errs.Invalid(map[string]string{"throttle_kbps": "限速须在 0 到 10000000 kbps 之间（0 不限速），留空跟随套餐"})
	}
	changed := false
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		m, err := s.lockForAdmin(ctx, subID)
		if err != nil {
			return err
		}
		if StateAt(m.Status, m.CurrentPeriodEnd, m.RenewalClosedAt, m.ActivationPending, s.clock()) == StateEnded {
			return ErrAdminPlanEnded
		}
		if compare && !eqPtr(m.ThrottleKbpsOverride, expect) {
			return nil
		}
		changed = true
		if eqPtr(m.ThrottleKbpsOverride, kbps) {
			return nil
		}
		ok, err := s.repo.UpdateSubscription(ctx, m.ID, m.Status, map[string]any{"throttle_kbps_override": kbps})
		if err != nil {
			return subErr(err)
		}
		if !ok {
			return ErrStateChanged
		}
		s.rtChanged(ctx, tableSubscriptions, realtime.OpUpdate, m.ID, m.UserID)
		s.notifyRoster(ctx, m.ID)
		return s.writeAudit(ctx, ActionSpeedOverrideChanged, m.ID, map[string]any{
			"user_id": m.UserID.String(),
			"before":  m.ThrottleKbpsOverride,
			"after":   kbps,
		})
	})
	return changed, err
}
