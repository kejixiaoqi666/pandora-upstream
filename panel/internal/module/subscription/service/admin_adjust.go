package service

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

const (
	// ActionTrafficUsedSet 是后台直接改一份订阅流量主行已用量的审计动作。
	ActionTrafficUsedSet = "subscription.traffic_used_set"
	// maxAdminUsedBytes 是后台能写的已用量上限（1 PiB；已用可以超过上限，所以不按 10 TiB 卡）。
	maxAdminUsedBytes int64 = 1 << 50
	// adjustReason 是「调整」表单交给要原因的单项写入的系统原因（用户定：不填原因，由系统写）。
	adjustReason = "管理员调整"
)

// AdminNotes 由 identity 实现（*identitysvc.Service 直接满足）：「调整」表单里的备注是属主账号的后台备注，表归 identity。
// displayName 传 nil 表示不改显示名；加入调用方事务，先锁用户行。
type AdminNotes interface {
	AdminSetNote(ctx context.Context, userID uuid.UUID, displayName, adminNote *string) error
}

// UseAdminNotes 只在启动装配时调用（不并发安全）。
func (s *Service) UseAdminNotes(n AdminNotes) { s.notes = n }

// AdminAdjustment 是后台「调整」表单一次提交的各项（用户 2026-11-10 定，向 Xboard 的单表单靠拢）：nil = 这一项不改。
// 订阅类的项落在这一份订阅上，备注是属主账号的后台备注（identity）。
type AdminAdjustment struct {
	PlanID *uuid.UUID
	// Traffic 是流量：订阅套餐是每期流量的长期覆盖（mode 为 plan / limit / unlimited），一次性套餐是总量上限（limit / unlimited）
	Traffic *TrafficAdjust
	// UsedBytes 是流量主行（订阅套餐的本期、一次性的总量）的已用量
	UsedBytes *int64
	PeriodEnd *time.Time
	// Speed 是限速覆盖：Kbps nil 跟随套餐、0 不限速
	Speed *SpeedAdjust
	// Devices 是设备数覆盖：Limit nil 跟随套餐、0 不限
	Devices *DevicesAdjust
	// AdminNote 是属主账号的后台备注，空串清除
	AdminNote *string
}

// TrafficAdjust 是「调整」表单的流量一项。
type TrafficAdjust struct {
	Mode  string
	Limit *int64
}

// SpeedAdjust 是「调整」表单的限速一项。
type SpeedAdjust struct{ Kbps *int }

// DevicesAdjust 是「调整」表单的设备数一项。
type DevicesAdjust struct{ Limit *int }

// 「调整」表单的字段键（422 的 fields 按它标到表单上）。
const (
	AdjustPlan      = "plan_id"
	AdjustTraffic   = "traffic"
	AdjustUsed      = "used_bytes"
	AdjustPeriodEnd = "period_end"
	AdjustSpeed     = "throttle_kbps"
	AdjustDevices   = "device_limit"
	AdjustNote      = "admin_note"
)

// AdminAdjust 在一个事务里改完表单里给了的每一项，任一项失败整笔回滚（字段错误按表单键返回）。
// 每一项照它的单项入口写自己的审计与事件（同值的项不写），所以审计里看到的是逐项的前后值；返回这次处理过的项（按表单键；同值的项也在里面）。
// 顺序：备注（先锁用户行，与 lockForAdmin「先用户、后订阅」同序）→ 套餐 → 流量 → 已用 → 到期 → 限速 → 设备数。
// 不动钱：余额与佣金不在这里。
func (s *Service) AdminAdjust(ctx context.Context, subID uuid.UUID, a AdminAdjustment) ([]string, error) {
	if _, err := adminPrincipal(ctx); err != nil {
		return nil, err
	}
	if a.PlanID == nil && a.Traffic == nil && a.UsedBytes == nil && a.PeriodEnd == nil && a.Speed == nil && a.Devices == nil && a.AdminNote == nil {
		return nil, errs.Invalid(map[string]string{"adjust": "没有要改的内容"})
	}
	if a.UsedBytes != nil && (*a.UsedBytes < 0 || *a.UsedBytes > maxAdminUsedBytes) {
		return nil, errs.Invalid(map[string]string{AdjustUsed: "已用流量须在 0 到 1 PiB 之间"})
	}
	var done []string
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		done = nil
		rows, err := s.repo.SubscriptionsByIDs(ctx, []uuid.UUID{subID})
		if err != nil {
			return subErr(err)
		}
		if len(rows) == 0 {
			return errs.New(errs.NotFound)
		}
		if a.AdminNote != nil {
			if rows[0].UserID == uuid.Nil {
				return errs.New(errs.NotFound)
			}
			if s.notes == nil {
				return errs.Wrap(errs.Internal, errors.New("subscription: AdminNotes 没有装配"))
			}
			if err := s.notes.AdminSetNote(ctx, rows[0].UserID, nil, a.AdminNote); err != nil {
				return asAdjustField(err, AdjustNote)
			}
			done = append(done, AdjustNote)
		}
		m, err := s.lockForAdmin(ctx, subID)
		if err != nil {
			return err
		}
		if a.PlanID != nil && *a.PlanID != m.PlanID {
			if _, err := s.AdminChangePlan(ctx, subID, *a.PlanID); err != nil {
				return asAdjustField(err, AdjustPlan)
			}
			done = append(done, AdjustPlan)
		}
		if a.Traffic != nil {
			if err := s.adjustTraffic(ctx, subID, *a.Traffic); err != nil {
				return asAdjustField(err, AdjustTraffic)
			}
			done = append(done, AdjustTraffic)
		}
		if a.UsedBytes != nil {
			if err := s.setTrafficUsed(ctx, subID, *a.UsedBytes); err != nil {
				return asAdjustField(err, AdjustUsed)
			}
			done = append(done, AdjustUsed)
		}
		if a.PeriodEnd != nil && !a.PeriodEnd.Equal(m.CurrentPeriodEnd) {
			if _, err := s.AdminSetPeriodEnd(ctx, subID, *a.PeriodEnd, adjustReason); err != nil {
				return asAdjustField(err, AdjustPeriodEnd)
			}
			done = append(done, AdjustPeriodEnd)
		}
		if a.Speed != nil {
			if err := s.AdminSetSpeedOverride(ctx, subID, a.Speed.Kbps); err != nil {
				return asAdjustField(err, AdjustSpeed)
			}
			done = append(done, AdjustSpeed)
		}
		if a.Devices != nil {
			if err := s.AdminSetDeviceLimit(ctx, subID, a.Devices.Limit); err != nil {
				return asAdjustField(err, AdjustDevices)
			}
			done = append(done, AdjustDevices)
		}
		return nil
	})
	return done, err
}

// adjustTraffic 按套餐类型落流量一项：订阅套餐写每期流量覆盖，一次性套餐改总量行的上限（总量不清零，本来就长期有效）。
func (s *Service) adjustTraffic(ctx context.Context, subID uuid.UUID, t TrafficAdjust) error {
	m, err := s.lockForAdmin(ctx, subID)
	if err != nil {
		return err
	}
	plan, err := s.planOf(ctx, m.PlanID)
	if err != nil {
		return err
	}
	if plan.Kind == catalogsvc.KindSubscription {
		return s.AdminSetTrafficOverride(ctx, subID, t.Mode, t.Limit)
	}
	switch t.Mode {
	case TrafficLimit:
		if t.Limit == nil {
			return errs.Invalid(map[string]string{"limit_bytes": "请填流量"})
		}
	case TrafficUnlimited:
		if t.Limit != nil {
			return errs.Invalid(map[string]string{"limit_bytes": "不限时不填流量"})
		}
	default:
		return errs.Invalid(map[string]string{"mode": "一次性套餐的流量是总量，只能填具体流量或不限"})
	}
	row, err := s.mainTrafficRow(ctx, m, plan)
	if err != nil {
		return err
	}
	if eqPtr(row.LimitValue, t.Limit) {
		return nil
	}
	return s.AdminSetQuotaLimit(ctx, subID, MetricTraffic, PeriodTotal, t.Limit, adjustReason)
}

// setTrafficUsed 把流量主行的已用量改成 bytes（已停用的 409；同值不写）。写订阅事件 traffic_used_set 与审计（前后值）。
// 已用与套餐上限无关，可以填得比上限大（用尽即移出名单，与节点上报超额同口径）；送的量与上限都不动。
func (s *Service) setTrafficUsed(ctx context.Context, subID uuid.UUID, bytes int64) error {
	if _, err := adminPrincipal(ctx); err != nil {
		return err
	}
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
	row, err := s.mainTrafficRow(ctx, m, plan)
	if err != nil {
		return err
	}
	if row.Consumed == bytes {
		return nil
	}
	if err := s.repo.UpdateQuota(ctx, row.ID, map[string]any{"consumed": bytes}); err != nil {
		return subErr(err)
	}
	s.rtChanged(ctx, tableSubscriptions, realtime.OpUpdate, m.ID, m.UserID)
	s.notifyRoster(ctx, m.ID)
	return s.writeAudit(ctx, ActionTrafficUsedSet, m.ID, map[string]any{
		"user_id": m.UserID.String(),
		"period":  row.Period,
		"before":  row.Consumed,
		"after":   bytes,
		"reason":  adjustReason,
	})
}

// mainTrafficRow 取一份订阅的流量主行（trafficPeriod：一次性 total、按月重置 month、其余 cycle）；没有回 422。
func (s *Service) mainTrafficRow(ctx context.Context, m model.Subscription, plan catalogsvc.Plan) (model.QuotaBalance, error) {
	main := trafficPeriod(plan)
	quotas, err := s.repo.QuotasBySubscriptions(ctx, []uuid.UUID{m.ID}, true)
	if err != nil {
		return model.QuotaBalance{}, subErr(err)
	}
	for _, q := range quotas {
		if q.Metric == MetricTraffic && q.Period == main {
			return q, nil
		}
	}
	return model.QuotaBalance{}, errs.Invalid(map[string]string{"metric": "这一份没有流量配额"})
}

// asAdjustField 把单项入口的字段错误收成表单的一个键（单项入口的键是 limit_bytes、mode、limit 之类，表单上一项只有一个输入）；
// 别的错误原样返回。
func asAdjustField(err error, key string) error {
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.ValidationFailed || len(e.Fields) == 0 {
		return err
	}
	if _, ok := e.Fields[key]; ok && len(e.Fields) == 1 {
		return err
	}
	for _, msg := range e.Fields {
		return errs.Invalid(map[string]string{key: msg})
	}
	return err
}
