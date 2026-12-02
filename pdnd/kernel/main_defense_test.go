package kernel

import (
	"os"
	"testing"
)

// 整个包的测试默认把防御层关掉：测试都从 127.0.0.1 来，成百上千次故意的认证失败会把这个地址
// 升到 L3，互相污染。防御层自己的测试（source_guard_test.go 等）用 withDefense 显式打开并换一个
// 全新的引擎。
func TestMain(m *testing.M) {
	c := DefaultDefenseConfig()
	c.Master = DefenseOff
	SetDefenseConfig(c)
	os.Exit(m.Run())
}

// withDefense 用给定配置与一个全新的引擎跑测试，结束后还原。
func withDefense(t *testing.T, g *sourceGuard, mutate func(*DefenseConfig)) *sourceGuard {
	t.Helper()
	if g == nil {
		g = newSourceGuard(defaultSourceGuard.now)
	}
	prevGuard, prevCfg := defaultSourceGuard, CurrentDefenseConfig()
	cfg := DefaultDefenseConfig()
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
