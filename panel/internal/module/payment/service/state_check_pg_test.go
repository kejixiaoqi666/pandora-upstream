package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 支付意图、挂账案的转换表与库里的取值 CHECK 一致（两边改了一边，这里变红）。
func TestPaymentStatusChecksMatchGo(t *testing.T) {
	d := testkit.DB(t)
	testkit.AssertCheckValues(t, d, "payment_intents", "status", testkit.TransitionStates(intentTransitions))
	testkit.AssertCheckValues(t, d, "late_payment_cases", "status", testkit.TransitionStates(lateTransitions))
}
