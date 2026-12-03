package service

// 配额周期滚动（subscription:roll_quota，每 10 分钟）：把周期已过的配额行滚到下一期，已用量清零、写流量重置日志。
//
//	day / month  自然周期，独立于订阅周期（年付套餐按月给流量、月付套餐按日限量）；新周期从旧周期末起。
//	             流量的月行若属于按月重置的订阅套餐（plans.traffic_reset = month，rollTargets 的 follow）是该套餐的主行：与 cycle 行一样，
//	             滚进新月时上限按套餐当前版本写、并把订阅的 plan_version_id 切到当前版本，日志记 cycle_roll；其余 day / month 行不跟版本。
//	cycle        跟订阅的计费周期：提前续费不动本期 cycle 行（本期剩余照常用到原到期日），到点由这里滚进新周期，
//	             上限按套餐当前版本写（救回折算加进来的只属于上一期），日志记 renewal；滚进新周期时本期送的量（bonus_value）清零，
//	             订阅套餐在 cycle 行滚动时把 plan_version_id 切到套餐当前版本（一次性套餐是 total 行不滚动、不受影响）。
//	过长的旧行   周期末被错写成订阅周期末的 day / month 行，从 period_start 按自然周期数到最近一个已过的边界，一步追上。
//	落后多期     任务停过时也一步追上、只写一条重置日志，不逐期补发。
//
// 已过期或走过到期日的订阅不滚：那种情况该停服，不是发新一轮流量。分批、每批一个短事务；锁按 id、SKIP LOCKED，
// 与节点扣量同序，正在被扣量锁着的行这批跳过。清零前的用量取 UPDATE 的 RETURNING OLD.consumed（含刚提交的并发扣量）。
// 第一遍之后还有到期的行（被锁跳过）就隔 rollQuotaRetryDelay 再补一遍，仍锁着的留给下一轮。
// 周期起止只在 Go 里算（period.go），SQL 只筛到期行、加锁、批量写。滚动清零会让超额用户重新可用，提交后通知名单。

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/subscription/model"
	"github.com/aegispanel/aegis/internal/module/subscription/repo"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// 配额滚动的分批参数：每批一个短事务、至多 rollQuotaBatch 行，一遍至多 rollQuotaMaxBatches 批；被锁跳过的隔 rollQuotaRetryDelay 补一遍。
const (
	rollQuotaBatch      = 500
	rollQuotaMaxBatches = 100
	rollQuotaRetryDelay = 500 * time.Millisecond
)

// RollStats 是一轮配额滚动的结果。
type RollStats struct {
	// Rolled 是滚动的 day / month 行数，Cycle 是滚动的 cycle 行数
	Rolled int
	Cycle  int
	// Switched 是滚进新周期时切到套餐当前版本的订阅数
	Switched int
	// Passes 是跑了几遍（1 或 2）
	Passes int
}

// RollQuotas 把周期已过的配额滚到下一期（见文件头）。
func (s *Service) RollQuotas(ctx context.Context) (RollStats, error) {
	var st RollStats
	if err := s.rollPass(ctx, &st); err != nil {
		return st, err
	}
	remain, err := s.repo.QuotaRollsRemain(ctx, s.clock())
	if err != nil {
		return st, subErr(err)
	}
	if !remain {
		return st, nil
	}
	select {
	case <-ctx.Done():
		return st, ctx.Err()
	case <-time.After(rollQuotaRetryDelay):
	}
	return st, s.rollPass(ctx, &st)
}

// rollPass 滚一遍：分批，直到一批不满、一批一行没滚（全被跳过，防空转）或批数用完。
func (s *Service) rollPass(ctx context.Context, st *RollStats) error {
	st.Passes++
	for b := 0; b < rollQuotaMaxBatches; b++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		selected, applied, err := s.rollBatch(ctx, st)
		if err != nil {
			return fmt.Errorf("配额滚动: %w", err)
		}
		if selected < rollQuotaBatch || applied == 0 {
			return nil
		}
	}
	return nil
}

// rollBatch 在一个事务里锁一批到期行、算新周期、批量写回并记重置日志；统计只在提交成功后累加。
func (s *Service) rollBatch(ctx context.Context, st *RollStats) (selected, applied int, err error) {
	var dayMonth, cycle, switched int
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		dayMonth, cycle, switched = 0, 0, 0
		now := s.clock()
		cands, err := s.repo.LockDueQuotaRolls(ctx, now, rollQuotaBatch)
		if err != nil {
			return subErr(err)
		}
		selected = len(cands)
		if selected == 0 {
			return nil
		}
		versions, targets, follow, err := s.rollTargets(ctx, cands)
		if err != nil {
			return err
		}
		rolls := make([]repo.QuotaRoll, 0, len(cands))
		byID := make(map[uuid.UUID]repo.QuotaRollCandidate, len(cands))
		for _, c := range cands {
			roll, ok := planRoll(c, now, versions, targets, follow[c.ID])
			if !ok {
				continue
			}
			rolls = append(rolls, roll)
			byID[c.ID] = c
		}
		rolled, err := s.repo.ApplyQuotaRolls(ctx, rolls, now)
		if err != nil {
			return subErr(err)
		}
		applied = len(rolled)
		logs := make([]model.ResetLog, 0, len(rolled))
		subIDs := make([]uuid.UUID, 0, len(rolled))
		cycleSwitch := map[uuid.UUID]repo.QuotaRollCandidate{}
		for _, r := range rolled {
			c := byID[r.ID]
			reason := ResetCycleRoll
			if c.Period == PeriodCycle {
				reason = ResetRenewal
				cycle++
			} else {
				dayMonth++
			}
			if follow[c.ID] {
				tv := targets[c.SubscriptionID]
				if tv != uuid.Nil && tv != c.PlanVersionID {
					if _, ok := cycleSwitch[c.SubscriptionID]; !ok {
						cycleSwitch[c.SubscriptionID] = c
					}
				}
			}
			logs = append(logs, model.ResetLog{
				SubscriptionID: r.SubscriptionID,
				UserID:         c.UserID,
				Metric:         r.Metric,
				Reason:         reason,
				ConsumedBefore: r.ConsumedBefore,
				ConsumedAfter:  0,
			})
			subIDs = append(subIDs, r.SubscriptionID)
		}
		if err := s.repo.InsertResetLogs(ctx, logs); err != nil {
			return subErr(err)
		}
		sw := make([]repo.VersionSwitch, 0, len(cycleSwitch))
		for subID, c := range cycleSwitch {
			sw = append(sw, repo.VersionSwitch{
				SubscriptionID: subID,
				From:           c.PlanVersionID,
				To:             targets[subID],
			})
		}
		switchedIDs, err := s.repo.SwitchPlanVersions(ctx, sw, now)
		if err != nil {
			return subErr(err)
		}
		switched = len(switchedIDs)
		for _, id := range switchedIDs {
			c := cycleSwitch[id]
			s.rtChanged(ctx, tableSubscriptions, realtime.OpUpdate, id, c.UserID)
		}
		// notifyRoster 按订阅去重（AfterCommit 的键），同一份的几行只通知一次
		s.notifyRoster(ctx, subIDs...)
		return nil
	})
	if err == nil {
		st.Rolled += dayMonth
		st.Cycle += cycle
		st.Switched += switched
	}
	return selected, applied, err
}

// maybeFollowsVersion 判断一条到期行有没有可能跟套餐版本走：cycle 行，以及流量的月行（要再看套餐是不是按月重置）。
func maybeFollowsVersion(c repo.QuotaRollCandidate) bool {
	return c.Period == PeriodCycle || (c.Period == PeriodMonth && c.Metric == MetricTraffic)
}

// rollTargets 读跟版本走的行滚动要用的目标版本与版本定义，并给出哪些候选行（按配额行 id）跟版本走：
// cycle 行都跟；流量的月行只有所属套餐是按月重置（plans.traffic_reset = month）的订阅套餐才跟——
// 别的套餐上的 day / month 行是独立窗口，不刷新上限、不带动切版本。没有可能跟版本走的行不读 catalog。
func (s *Service) rollTargets(ctx context.Context, cands []repo.QuotaRollCandidate) (map[uuid.UUID]catalogsvc.Version, map[uuid.UUID]uuid.UUID, map[uuid.UUID]bool, error) {
	targets := make(map[uuid.UUID]uuid.UUID)
	follow := make(map[uuid.UUID]bool)
	planSeen := map[uuid.UUID]bool{}
	var planIDs []uuid.UUID
	for _, c := range cands {
		if !maybeFollowsVersion(c) {
			continue
		}
		if !planSeen[c.PlanID] {
			planSeen[c.PlanID] = true
			planIDs = append(planIDs, c.PlanID)
		}
	}
	if len(planIDs) == 0 {
		return map[uuid.UUID]catalogsvc.Version{}, map[uuid.UUID]uuid.UUID{}, follow, nil
	}
	plans, err := s.catalog.PlansByIDs(ctx, planIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, c := range cands {
		if !maybeFollowsVersion(c) {
			continue
		}
		p, ok := plans[c.PlanID]
		if c.Period == PeriodMonth && (!ok || p.Kind != catalogsvc.KindSubscription || p.TrafficReset != catalogsvc.TrafficResetMonth) {
			continue
		}
		follow[c.ID] = true
		targets[c.SubscriptionID] = c.PlanVersionID
		if !ok || p.Kind != catalogsvc.KindSubscription {
			continue
		}
		if p.CurrentVersionID != nil {
			targets[c.SubscriptionID] = *p.CurrentVersionID
		}
	}
	verSeen := map[uuid.UUID]bool{}
	var versionIDs []uuid.UUID
	for _, vID := range targets {
		if !verSeen[vID] {
			verSeen[vID] = true
			versionIDs = append(versionIDs, vID)
		}
	}
	versions, err := s.catalog.VersionsByIDs(ctx, versionIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	out := make(map[uuid.UUID]catalogsvc.Version, len(versions))
	for id, v := range versions {
		p, ok := plans[v.PlanID]
		if !ok {
			out[id] = v
			continue
		}
		out[id] = withPlanTraffic(v, p)
	}
	return out, targets, follow, nil
}

// planRoll 算一条到期行的新周期；不该滚（没走过任何自然边界、未知周期）返回 false。follow 是这一行跟不跟套餐版本走（rollTargets 算的）：
// 只对月行有意义，为真时上限按目标版本刷新；cycle 行总是按目标版本刷新。
func planRoll(c repo.QuotaRollCandidate, now time.Time, versions map[uuid.UUID]catalogsvc.Version, targets map[uuid.UUID]uuid.UUID, follow bool) (repo.QuotaRoll, bool) {
	switch c.Period {
	case PeriodDay, PeriodMonth:
		start, ok := naturalRollStart(c.Period, c.PeriodStart, c.PeriodEnd, now)
		if !ok {
			return repo.QuotaRoll{}, false
		}
		end := QuotaPeriodEnd(c.Period, start, time.Time{})
		roll := repo.QuotaRoll{ID: c.ID, PeriodStart: start, PeriodEnd: *end}
		// 流量月行（按月重置套餐的主行，follow 为真）与 cycle 行一样，滚进新月时上限按套餐当前版本写；版本里没有这一行的定义就不动上限
		if follow {
			targetVID := targets[c.SubscriptionID]
			if targetVID == uuid.Nil {
				targetVID = c.PlanVersionID
			}
			if v, ok := versions[targetVID]; ok {
				if def, ok := quotaDef(v, c.Metric, PeriodMonth); ok {
					roll.SetLimit, roll.Limit = true, def.Limit
				}
			}
			rollOverride(&roll, c)
		}
		return roll, true
	case PeriodCycle:
		start, end := cycleRollWindow(c.PeriodEnd, c.SubPeriodEnd, now, c.SnapshotInterval, c.SnapshotIntervalCount)
		roll := repo.QuotaRoll{ID: c.ID, PeriodStart: start, PeriodEnd: end}
		targetVID := targets[c.SubscriptionID]
		if targetVID == uuid.Nil {
			targetVID = c.PlanVersionID
		}
		// 版本里没有这一行的定义（读不到版本、或一次性套餐遗留的 cycle 行）就不动上限
		if v, ok := versions[targetVID]; ok {
			if def, ok := quotaDef(v, c.Metric, PeriodCycle); ok {
				roll.SetLimit, roll.Limit = true, def.Limit
			}
		}
		rollOverride(&roll, c)
		return roll, true
	}
	return repo.QuotaRoll{}, false
}

// rollOverride 让订阅上的每期流量覆盖（overrides.go）压过版本定义：只对流量主行（cycle 行、跟版本走的月行）调用。
func rollOverride(roll *repo.QuotaRoll, c repo.QuotaRollCandidate) {
	if c.Metric != MetricTraffic || (!c.TrafficUnlimitedOverride && c.TrafficLimitOverride == nil) {
		return
	}
	roll.SetLimit, roll.Limit = true, c.TrafficLimitOverride
}

// overlongPeriod 判断 day / month 行的周期末是否被错写得过长（日多出 1 小时以上、月多出 4 天以上，容差吸收月末差异）。
func overlongPeriod(period string, start, end time.Time) bool {
	start, end = start.UTC(), end.UTC()
	switch period {
	case PeriodDay:
		return end.After(start.Add(25 * time.Hour))
	case PeriodMonth:
		return end.After(start.AddDate(0, 1, 4))
	}
	return false
}

// naturalRollStart 算 day / month 行的新周期起点：从锚点（正常行是旧 period_end，过长的旧行是 period_start）
// 按自然周期数到最近一个不晚于 now 的边界。没有走过任何边界（不该滚）返回 false。
func naturalRollStart(period string, start, end, now time.Time) (time.Time, bool) {
	start, end, now = start.UTC(), end.UTC(), now.UTC()
	overlong := overlongPeriod(period, start, end)
	anchor := end
	if overlong {
		anchor = start
	}
	if anchor.After(now) {
		return time.Time{}, false
	}
	var k int
	var step func(k int) time.Time
	switch period {
	case PeriodDay:
		// 每次都从锚点加 k，不逐期累加，免得月末漂移
		step = func(k int) time.Time { return anchor.AddDate(0, 0, k) }
		k = int(now.Sub(anchor) / (24 * time.Hour))
	case PeriodMonth:
		step = func(k int) time.Time { return anchor.AddDate(0, k, 0) }
		k = (now.Year()-anchor.Year())*12 + int(now.Month()) - int(anchor.Month())
	default:
		return time.Time{}, false
	}
	for k > 0 && step(k).After(now) {
		k--
	}
	if overlong && k == 0 {
		return time.Time{}, false
	}
	return step(k), true
}

// cycleRollWindow 算 cycle 行的新周期：起点是旧 period_end，终点按订阅的计费周期（NextCycleEnd，零头并进最后一期）；
// 新周期仍不晚于 now（任务停过）就接着往后推，直到越过 now 或到订阅到期。
func cycleRollWindow(oldEnd, subEnd, now time.Time, interval string, count int) (start, end time.Time) {
	subEnd = subEnd.UTC()
	start = oldEnd.UTC()
	end = NextCycleEnd(start, subEnd, interval, count)
	for !end.After(now) && end.Before(subEnd) {
		start = end
		end = NextCycleEnd(start, subEnd, interval, count)
	}
	return start, end
}
