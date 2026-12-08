package service

// 本文件实现 identity 后台用户列表、用户详情要的订阅数据端口（OpsSubscriptions.AdminSubs）。

import (
	"context"

	identitysvc "github.com/aegispanel/aegis/internal/module/identity/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// AdminSubs 批量取用户的全部订阅（后台用户列表、详情）；每个入参用户都在结果里。
func (s *Service) AdminSubs(ctx context.Context, userIDs []uuid.UUID) (map[uuid.UUID]identitysvc.AdminUserSubs, error) {
	if len(userIDs) == 0 {
		return map[uuid.UUID]identitysvc.AdminUserSubs{}, nil
	}
	summaries, _, err := s.summarize(ctx, userIDs)
	if err != nil {
		return nil, err
	}
	onlineBySub := s.adminOnlineCounts(ctx, summaries)
	// 试用标记整批一条 SQL（按 subscription_trials 主键 user_id），列表一页也只查一次
	trialSubs, err := s.repo.TrialSubscriptionIDs(ctx, userIDs)
	if err != nil {
		return nil, subErr(err)
	}
	out := make(map[uuid.UUID]identitysvc.AdminUserSubs, len(userIDs))
	for _, uid := range userIDs {
		us := summaries[uid]
		subs := make([]identitysvc.AdminSub, 0, len(us.Subscriptions))
		for _, sm := range us.Subscriptions {
			sub := adminSubFrom(sm, onlineBySub[sm.ID])
			_, sub.IsTrial = trialSubs[sm.ID]
			subs = append(subs, sub)
		}
		var current *identitysvc.AdminSub
		if us.Current != nil {
			for i := range subs {
				if subs[i].ID == us.Current.ID {
					cur := subs[i]
					current = &cur
					break
				}
			}
		}
		out[uid] = identitysvc.AdminUserSubs{
			Subscriptions: subs,
			Current:       current,
		}
	}
	return out, nil
}

// adminOnlineCounts 收拢全部订阅 id，至多调用一次 OnlineDeviceCounts；失败或没装配时全部按 0。
func (s *Service) adminOnlineCounts(ctx context.Context, summaries map[uuid.UUID]UserSubscriptions) map[uuid.UUID]int {
	if s.online == nil {
		return map[uuid.UUID]int{}
	}
	ids := make([]uuid.UUID, 0)
	for _, us := range summaries {
		for _, sm := range us.Subscriptions {
			ids = append(ids, sm.ID)
		}
	}
	if len(ids) == 0 {
		return map[uuid.UUID]int{}
	}
	counts, err := s.online.OnlineDeviceCounts(ctx, ids)
	if err != nil {
		plog.From(ctx).Warn("读取在线设备数失败，按 0 显示", zap.Error(err))
		return map[uuid.UUID]int{}
	}
	return counts
}

func adminSubFrom(sm Summary, online int) identitysvc.AdminSub {
	quotas := make([]identitysvc.AdminQuota, 0, len(sm.Quotas))
	for _, q := range sm.Quotas {
		quotas = append(quotas, identitysvc.AdminQuota{
			Metric:    q.Metric,
			Period:    q.Period,
			Limit:     q.Limit,
			Consumed:  q.Consumed,
			Remaining: q.Remaining,
		})
	}
	return identitysvc.AdminSub{
		ID:                   sm.ID,
		PlanID:               sm.PlanID,
		Label:                sm.Label,
		PlanName:             sm.PlanName,
		PlanVersion:          sm.PlanVersion,
		Status:               sm.Status,
		Live:                 sm.State == StateLive,
		PeriodStart:          sm.PeriodStart,
		PeriodEnd:            sm.PeriodEnd,
		Permanent:            sm.Permanent,
		Amount:               sm.Price.Amount,
		Quotas:               quotas,
		DeviceLimitOverride:  sm.DeviceLimit,
		PlanMaxDevices:       sm.PlanMaxDevices,
		TrafficOverride:      trafficModeOf(sm.Overrides),
		TrafficOverrideBytes: sm.Overrides.trafficLimitCol(),
		PlanTrafficBytes:     sm.PlanUsage.TrafficBytes,
		ThrottleOverrideKbps: sm.Overrides.Throttle,
		PlanThrottleKbps:     sm.PlanUsage.ThrottleKbps,
		OnlineDevices:        online,
		PausedAt:             sm.PausedAt,
		PausedBy:             sm.PausedBy,
		InactivityExempt:     sm.InactivityExempt,
	}
}

// PurgeHoldings 是挡着彻底删除、但 AdminSubs 不含的持有：还在生效的分销订阅（卖给客户的）与还有效的付费节点授权。
// 彻底删除不替分销商终止客户的订阅，也不删掉付费授权而不退钱（Q4 口径，协调线程 12-01 定）。
func (s *Service) PurgeHoldings(ctx context.Context, userID uuid.UUID) (identitysvc.PurgeHoldings, error) {
	resellerLive, paidGrants, err := s.repo.PurgeHoldingCounts(ctx, userID, s.clock())
	if err != nil {
		return identitysvc.PurgeHoldings{}, subErr(err)
	}
	return identitysvc.PurgeHoldings{ResellerSubscriptions: int(resellerLive), PaidNodeGrants: int(paidGrants)}, nil
}
