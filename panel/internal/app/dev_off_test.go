//go:build !dev

package app

import (
	"testing"

	"github.com/aegispanel/aegis/internal/pkg/config"
)

// 正式构建（不带 -tags dev）即使 env=development 也没有 /__dev。
func TestReleaseBuildHasNoDevRoutes(t *testing.T) {
	dev := devTestEngines(t, config.EnvDevelopment)
	if len(dev) > 0 {
		t.Fatalf("正式构建挂了开发接口：%v", dev)
	}
}
