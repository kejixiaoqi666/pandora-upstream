package service

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/pkg/integrity"
)

// PlanLiveSubscriptions 是一个套餐下此刻有效的订阅：份数与最多 integrity.SampleLimit 个订阅 id（新的在前）。
type PlanLiveSubscriptions struct {
	PlanID uuid.UUID
	Count  int64
	Sample []string
}

// LiveSubscriptionsByPlan 按套餐数 active 且没到期的订阅（report 的「有效订阅的线路里没有可服务节点」巡检用）。
// 管理员的订阅不算：他们拿全部池的节点，不看套餐线路。流量用尽的照样算——续了流量就要有节点可用。
func (s *Service) LiveSubscriptionsByPlan(ctx context.Context, now time.Time) ([]PlanLiveSubscriptions, error) {
	admins, err := s.adminIDs(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := s.repo.LiveSubscriptionsByPlan(ctx, now, admins)
	if err != nil {
		return nil, err
	}
	out := make([]PlanLiveSubscriptions, len(rows))
	for i, r := range rows {
		out[i] = PlanLiveSubscriptions{PlanID: r.PlanID, Count: r.N, Sample: []string{}}
		if r.Sample != "" {
			out[i].Sample = strings.Split(r.Sample, ",")
		}
	}
	return out, nil
}

// 数据巡检（report:integrity 每 30 分钟调一次，只读）：到期扫描 subscription:expire 每分钟一轮，
// 落后超过 IntegrityGrace 就说明任务卡了（worker 没跑、批次一直失败）或有行被长期锁着。
// 停发不靠它（名单与拉取按 current_period_end 现算），但状态、关窗、吊销旧链接、到期事件都停在半截。

// IntegrityGrace 是到期扫描允许落后的时长：十个任务周期，盖过 SKIP LOCKED 跳过的行与单轮上限（50 批 × 200 份）。
const IntegrityGrace = 10 * time.Minute

// CheckExpireOverdue 是「到期未停」：current_period_end 早于 now − IntegrityGrace 仍是 active 的订阅。样例是订阅 id。
func (s *Service) CheckExpireOverdue(ctx context.Context, now time.Time) (integrity.Result, error) {
	rows, err := s.repo.ExpireOverdueRows(ctx, now.Add(-IntegrityGrace))
	if err != nil {
		return integrity.Result{}, err
	}
	return integrity.FromRows(rows), nil
}

// CheckCloseOverdue 是「过期满 30 天未关窗」：已过期、renewal_closed_at 为空、current_period_end 早于
// now − RenewalWindow − IntegrityGrace 的订阅（旧链接本该吊销）。样例是订阅 id。
func (s *Service) CheckCloseOverdue(ctx context.Context, now time.Time) (integrity.Result, error) {
	rows, err := s.repo.CloseOverdueRows(ctx, now.Add(-RenewalWindow-IntegrityGrace))
	if err != nil {
		return integrity.Result{}, err
	}
	return integrity.FromRows(rows), nil
}
