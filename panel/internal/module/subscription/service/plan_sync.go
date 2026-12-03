package service

// 套餐保存时勾「同时更新老用户」（用户 2026-11-29 选 B）：这个订阅套餐的在用订阅当场切到套餐当前版本，
// 设备数、限速跟版本走；流量主行上限按新版本改（订阅自己的流量覆盖优先），已用量与本期送的量保留。
// 一次性套餐不同步（返回 0）。新版本有限流量、而订阅原来不限且没有主行时，不补建配额行（下个周期滚动时也不会补，已知限制）。

import (
	"context"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// SyncPlanVersion 实现 catalog 的 SubscriptionSync，加入调用方事务；返回切换的订阅数。
func (s *Service) SyncPlanVersion(ctx context.Context, planID, versionID uuid.UUID) (int, error) {
	plan, err := s.planOf(ctx, planID)
	if err != nil {
		return 0, err
	}
	if plan.Kind != catalogsvc.KindSubscription {
		return 0, nil
	}
	v, err := s.versionFor(ctx, planID, versionID)
	if err != nil {
		return 0, err
	}
	main := trafficPeriod(plan)
	// 新版本没有流量主行定义 = 不限流量
	var limit *int64
	if def, ok := quotaDef(withPlanTraffic(v, plan), MetricTraffic, main); ok {
		limit = def.Limit
	}

	subs, err := s.repo.LockPlanSyncSubs(ctx, planID, versionID)
	if err != nil || len(subs) == 0 {
		return 0, err
	}
	ids := make([]uuid.UUID, len(subs))
	bySub := make(map[uuid.UUID]repo.PlanSyncSub, len(subs))
	for i, sub := range subs {
		ids[i] = sub.ID
		bySub[sub.ID] = sub
	}
	quotas, err := s.repo.QuotasBySubscriptions(ctx, ids, true)
	if err != nil {
		return 0, err
	}
	var limits []repo.QuotaLimit
	for _, q := range quotas {
		if q.Metric != MetricTraffic || q.Period != main {
			continue
		}
		want := limit
		if sub := bySub[q.SubscriptionID]; sub.TrafficUnlimitedOverride || sub.TrafficLimitOverride != nil {
			want = sub.TrafficLimitOverride
		}
		if !sameLimit(q.LimitValue, want) {
			limits = append(limits, repo.QuotaLimit{ID: q.ID, Limit: want})
		}
	}
	at := s.clock()
	if err := s.repo.SetQuotaLimits(ctx, limits, at); err != nil {
		return 0, err
	}
	sw := make([]repo.VersionSwitch, len(subs))
	for i, sub := range subs {
		sw[i] = repo.VersionSwitch{SubscriptionID: sub.ID, From: sub.PlanVersionID, To: versionID}
	}
	switched, err := s.repo.SwitchPlanVersions(ctx, sw, at)
	if err != nil {
		return 0, err
	}
	for _, id := range switched {
		s.rtChanged(ctx, tableSubscriptions, realtime.OpUpdate, id, bySub[id].UserID)
	}
	s.notifyRosterBatch(ctx, switched)
	return len(switched), nil
}

// sameLimit 比较两个上限（nil = 不限）。
func sameLimit(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
