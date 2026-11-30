package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 卡密转换表与库里 gift_card_codes 的 status CHECK 一致（两边改了一边，这里变红）。
func TestGiftCodeStatusCheckMatchesGo(t *testing.T) {
	testkit.AssertCheckValues(t, testkit.DB(t), "gift_card_codes", "status", testkit.TransitionStates(codeTransitions))
}
