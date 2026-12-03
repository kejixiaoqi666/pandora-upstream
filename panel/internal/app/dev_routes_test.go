//go:build dev

package app

import (
	"slices"
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/config"
)

// 开发构建只在 env=development 挂 /__dev；test、production（哪怕误把开发构建部署出去）一条都不挂。
func TestDevRoutesOnlyInDevelopment(t *testing.T) {
	dev := devTestEngines(t, config.EnvDevelopment)
	for _, want := range []string{"GET /__dev", "GET /__dev/login", "GET /__dev/login/:email", "GET /__dev/preflight"} {
		if n := len(slices.DeleteFunc(slices.Clone(dev), func(s string) bool { return s != want })); n != 2 {
			t.Errorf("%s 应在两端各挂一次，实际 %d 次（%v）", want, n, dev)
		}
	}
	for _, env := range []string{config.EnvTest, config.EnvProduction} {
		if dev := devTestEngines(t, env); len(dev) > 0 {
			t.Errorf("env=%s 也挂了开发接口：%v", env, dev)
		}
	}
}
