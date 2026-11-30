package service

import (
	"slices"
	"testing"
)

// 订单转换表穷举：库里 5 态两两组合，只有这 4 条合法；终态没有出边；表里不出现库外的状态。
func TestCanTransitionOrder(t *testing.T) {
	allowed := map[[2]string]bool{
		{StatusPending, StatusPaid}:      true,
		{StatusPending, StatusCancelled}: true,
		{StatusPending, StatusExpired}:   true,
		{StatusPaid, StatusFulfilled}:    true,
	}
	for _, from := range FilterStatuses {
		for _, to := range FilterStatuses {
			if got, want := CanTransition(from, to), allowed[[2]string{from, to}]; got != want {
				t.Errorf("CanTransition(%s, %s) = %v，期望 %v", from, to, got, want)
			}
		}
	}
	for from, tos := range orderTransitions {
		if !slices.Contains(FilterStatuses, from) {
			t.Errorf("转换表里有库外状态 %q", from)
		}
		for _, to := range tos {
			if !slices.Contains(FilterStatuses, to) {
				t.Errorf("转换表里有库外状态 %q", to)
			}
		}
	}
	if CanTransition("refunded", StatusPending) || CanTransition(StatusPending, "refunded") || CanTransition("", StatusPaid) {
		t.Error("不认识的状态不该有转换")
	}
}
