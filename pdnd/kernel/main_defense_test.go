package kernel

import (
	"os"
	"testing"

	"github.com/aegispanel/nodeagent/kernel/transport/reality"
)

// 整个包的测试默认把防御层关掉：测试都从 127.0.0.1 来，成百上千次故意的认证失败会把这个地址
// 升到 L3，互相污染。防御层自己的测试（source_guard_test.go 等）用 withDefense 显式打开并换一个
// 全新的引擎。
//
// REALITY 的 dest 只连公网（reality.DestDialControl）；测试里的 dest 都在回环上，整个包放开，
// 拒内网与回环的用例（TestRealityDestDialsOnlyPublic）自己换回来。
func TestMain(m *testing.M) {
	reality.DestDialControl = nil
	c := DefaultDefenseConfig()
	c.Master = DefenseOff
	SetDefenseConfig(c)
	os.Exit(m.Run())
}

// localEnforceConfig 是本机 defense.json 写了 mode: enforce 时的配置：防御层不等面板，按各级基线工作。
// 防御层自己的测试用它显式打开。DefaultDefenseConfig 是没写 mode 的缺省，面板没给设置之前整层 off
// （defense_default_test.go 钉住）。
func localEnforceConfig() DefenseConfig {
	c := DefaultDefenseConfig()
	c.MasterUnset = false
	return c
}

// withDefense 用本机写了 mode: enforce 的配置（可再改）与一个全新的引擎跑测试，结束后还原。
func withDefense(t *testing.T, g *sourceGuard, mutate func(*DefenseConfig)) *sourceGuard {
	t.Helper()
	if g == nil {
		g = newSourceGuard(defaultSourceGuard.now)
	}
	prevGuard, prevCfg := defaultSourceGuard, CurrentDefenseConfig()
	cfg := localEnforceConfig()
	if mutate != nil {
		mutate(&cfg)
	}
	SetDefenseConfig(cfg)
	defaultSourceGuard = g
	t.Cleanup(func() {
		defaultSourceGuard = prevGuard
		SetDefenseConfig(*prevCfg)
	})
	return g
}
