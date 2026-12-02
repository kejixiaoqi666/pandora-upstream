package service

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/testkit"
)

// 节点服务状态、服务器状态的转换表与库里的取值 CHECK 一致（两边改了一边，这里变红）。
func TestNodeStatusChecksMatchGo(t *testing.T) {
	d := testkit.DB(t)
	testkit.AssertCheckValues(t, d, "nodes", "serving_status", testkit.TransitionStates(nodeServingTransitions))
	testkit.AssertCheckValues(t, d, "servers", "status", testkit.TransitionStates(serverStatusTransitions))
}
