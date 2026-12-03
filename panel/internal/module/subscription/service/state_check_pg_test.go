package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 订阅 status 的转换表与库里 subscriptions 的取值 CHECK 一致（两边改了一边，这里变红）。
func TestSubscriptionStatusCheckMatchesGo(t *testing.T) {
	testkit.AssertCheckValues(t, testkit.DB(t), "subscriptions", "status", testkit.TransitionStates(transitions))
}
