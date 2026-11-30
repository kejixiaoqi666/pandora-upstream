package wire

import (
	"strings"
	"testing"

	nodev1 "github.com/aegispanel/nodeapi/pandora/node/v1"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	"github.com/aegispanel/aegis/internal/pkg/defprofile"
)

// 面板的场景名对照与线格式枚举必须一一对应：新增场景只改枚举而忘了改对照，总览里就会出现 scenario_<n>。
func TestDefenseScenarioNamesMatchWire(t *testing.T) {
	for n, name := range nodev1.DefenseScenario_name {
		if n == 0 {
			continue
		}
		want := strings.ToLower(strings.TrimPrefix(name, "DEFENSE_SCENARIO_"))
		if got := securitysvc.DefenseScenarioName(int(n)); got != want {
			t.Errorf("场景 %d：线格式 %s 应对应 %q，面板得到 %q", n, name, want, got)
		}
	}
	for n, name := range securitysvc.DefenseScenarioNames {
		if _, ok := nodev1.DefenseScenario_name[int32(n)]; !ok {
			t.Errorf("面板有场景 %d(%s)，线格式没有", n, name)
		}
	}
	if got := securitysvc.DefenseScenarioName(63); got != "scenario_63" {
		t.Errorf("未知场景应回落成 scenario_<n>：%q", got)
	}
}

// 画像里用的场景编号与线格式一致。
func TestProfileScenarioConstantsMatchWire(t *testing.T) {
	want := map[int]nodev1.DefenseScenario{
		defprofile.ScenarioRealityReject:  nodev1.DefenseScenario_DEFENSE_SCENARIO_REALITY_REJECT,
		defprofile.ScenarioTLSGarbage:     nodev1.DefenseScenario_DEFENSE_SCENARIO_TLS_GARBAGE,
		defprofile.ScenarioHandshakeReset: nodev1.DefenseScenario_DEFENSE_SCENARIO_HANDSHAKE_RESET,
		defprofile.ScenarioSlowHandshake:  nodev1.DefenseScenario_DEFENSE_SCENARIO_SLOW_HANDSHAKE,
		defprofile.ScenarioProtocolJunk:   nodev1.DefenseScenario_DEFENSE_SCENARIO_PROTOCOL_GARBAGE,
		defprofile.ScenarioAuthFail:       nodev1.DefenseScenario_DEFENSE_SCENARIO_AUTH_FAIL,
		defprofile.ScenarioReplayHit:      nodev1.DefenseScenario_DEFENSE_SCENARIO_REPLAY_HIT,
		defprofile.ScenarioFallbackAbuse:  nodev1.DefenseScenario_DEFENSE_SCENARIO_FALLBACK_ABUSE,
		defprofile.ScenarioMultiPort:      nodev1.DefenseScenario_DEFENSE_SCENARIO_MULTI_PORT,
		defprofile.ScenarioThrottled:      nodev1.DefenseScenario_DEFENSE_SCENARIO_HANDSHAKE_THROTTLED,
		defprofile.ScenarioSynScan:        nodev1.DefenseScenario_DEFENSE_SCENARIO_SYN_SCAN,
		defprofile.ScenarioScannerFP:      nodev1.DefenseScenario_DEFENSE_SCENARIO_SCANNER_FP,
	}
	if len(want) != len(nodev1.DefenseScenario_name)-1 {
		t.Fatalf("线格式有 %d 个场景，画像常量表有 %d 个", len(nodev1.DefenseScenario_name)-1, len(want))
	}
	for n, wire := range want {
		if int32(n) != int32(wire) {
			t.Errorf("画像常量 %d 与线格式 %s=%d 不一致", n, wire, int32(wire))
		}
	}
}
