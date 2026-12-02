package service

import (
	"testing"

	"github.com/google/uuid"

	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// TestCandidatesOfCountsMonthlyResetTraffic 按月重置的套餐流量是 month 行：落点候选要把它当这一份的流量上限（不能看成「不限量」），
// 别的指标的行与不限量行不算。
func TestCandidatesOfCountsMonthlyResetTraffic(t *testing.T) {
	limit := int64(100 << 30)
	sub := func(qs ...subsvc.Quota) subsvc.UserSubscriptions {
		return subsvc.UserSubscriptions{Subscriptions: []subsvc.Summary{{
			Subscription: subsvc.Subscription{ID: uuid.New()},
			Quotas:       qs,
		}}}
	}
	for _, tc := range []struct {
		name          string
		q             subsvc.Quota
		unlimited     bool
		used, capWant int64
	}{
		{"cycle 行", subsvc.Quota{Metric: subsvc.MetricTraffic, Period: subsvc.PeriodCycle, Limit: &limit, Consumed: 7}, false, 7, limit},
		{"month 行", subsvc.Quota{Metric: subsvc.MetricTraffic, Period: subsvc.PeriodMonth, Limit: &limit, Consumed: 9}, false, 9, limit},
		{"total 行", subsvc.Quota{Metric: subsvc.MetricTraffic, Period: subsvc.PeriodTotal, Limit: &limit, Consumed: 3}, false, 3, limit},
		{"day 行不算", subsvc.Quota{Metric: subsvc.MetricTraffic, Period: subsvc.PeriodDay, Limit: &limit, Consumed: 1}, true, 0, 0},
		{"month 行不限量", subsvc.Quota{Metric: subsvc.MetricTraffic, Period: subsvc.PeriodMonth, Consumed: 5}, true, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := candidatesOf(sub(tc.q))
			if len(got) != 1 {
				t.Fatalf("候选数 %d", len(got))
			}
			c := got[0]
			if c.Unlimited != tc.unlimited || c.TrafficUsed != tc.used || c.TrafficCap != tc.capWant {
				t.Fatalf("unlimited=%v used=%d cap=%d，期望 %v %d %d", c.Unlimited, c.TrafficUsed, c.TrafficCap, tc.unlimited, tc.used, tc.capWant)
			}
		})
	}
}
