package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 券占用的转换表与库里 coupon_redemptions 的 status CHECK 一致（两边改了一边，这里变红）。
func TestRedemptionStatusCheckMatchesGo(t *testing.T) {
	m := map[string][]string{}
	for from, tos := range redemptionTransitions {
		for to := range tos {
			m[from] = append(m[from], to)
		}
	}
	testkit.AssertCheckValues(t, testkit.DB(t), "coupon_redemptions", "status", testkit.TransitionStates(m))
}
