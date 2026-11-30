package kernel

import (
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"
)

// 引擎的场景编号与线格式的 DefenseScenario 必须逐项相等：上报时直接用数值转换。
func TestScenarioNumbersMatchWireEnum(t *testing.T) {
	want := map[Scenario]nodev1.DefenseScenario{
		ScenarioRealityReject:      nodev1.DefenseScenario_DEFENSE_SCENARIO_REALITY_REJECT,
		ScenarioTLSGarbage:         nodev1.DefenseScenario_DEFENSE_SCENARIO_TLS_GARBAGE,
		ScenarioHandshakeReset:     nodev1.DefenseScenario_DEFENSE_SCENARIO_HANDSHAKE_RESET,
		ScenarioSlowHandshake:      nodev1.DefenseScenario_DEFENSE_SCENARIO_SLOW_HANDSHAKE,
		ScenarioProtocolGarbage:    nodev1.DefenseScenario_DEFENSE_SCENARIO_PROTOCOL_GARBAGE,
		ScenarioAuthFail:           nodev1.DefenseScenario_DEFENSE_SCENARIO_AUTH_FAIL,
		ScenarioReplayHit:          nodev1.DefenseScenario_DEFENSE_SCENARIO_REPLAY_HIT,
		ScenarioFallbackAbuse:      nodev1.DefenseScenario_DEFENSE_SCENARIO_FALLBACK_ABUSE,
		ScenarioMultiPort:          nodev1.DefenseScenario_DEFENSE_SCENARIO_MULTI_PORT,
		ScenarioHandshakeThrottled: nodev1.DefenseScenario_DEFENSE_SCENARIO_HANDSHAKE_THROTTLED,
		ScenarioSynScan:            nodev1.DefenseScenario_DEFENSE_SCENARIO_SYN_SCAN,
		ScenarioScannerFP:          nodev1.DefenseScenario_DEFENSE_SCENARIO_SCANNER_FP,
	}
	if len(want) != int(numScenarios)-1 {
		t.Fatalf("线格式缺场景：引擎有 %d 个，表里 %d 个", numScenarios-1, len(want))
	}
	for sc, wire := range want {
		if int32(sc) != int32(wire) {
			t.Errorf("%s 编号 %d 与线格式 %s=%d 不一致", sc, sc, wire, int32(wire))
		}
		if _, ok := nodev1.DefenseScenario_name[int32(sc)]; !ok {
			t.Errorf("线格式没有编号 %d", sc)
		}
	}
}
