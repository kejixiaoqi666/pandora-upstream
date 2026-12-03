package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 工单转换表里的状态与库里 tickets 的 status CHECK 一致（两边改了一边，这里变红）。
func TestTicketStatusCheckMatchesGo(t *testing.T) {
	testkit.AssertCheckValues(t, testkit.DB(t), "tickets", "status", testkit.TransitionStates(transitions))
}
