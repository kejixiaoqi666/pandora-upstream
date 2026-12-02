package app

import (
	"runtime/debug"
	"testing"
)

func TestBuildRevision(t *testing.T) {
	vcs := []debug.BuildSetting{{Key: "vcs.revision", Value: "abc123"}}
	cases := []struct {
		name     string
		injected string
		settings []debug.BuildSetting
		want     string
		ok       bool
	}{
		{"发版脚本注入的优先", "def456", vcs, "def456", true},
		{"没注入回落 vcs.revision", "", vcs, "abc123", true},
		// 正式包 -buildvcs=false：build info 里没有提交号
		{"都没有", "", []debug.BuildSetting{{Key: "-trimpath", Value: "true"}}, "未记录（构建未注入提交号）", false},
		{"vcs.revision 为空不算", "", []debug.BuildSetting{{Key: "vcs.revision", Value: ""}}, "未记录（构建未注入提交号）", false},
	}
	for _, c := range cases {
		got, _, ok := buildRevision(c.injected, c.settings)
		if got != c.want || ok != c.ok {
			t.Errorf("%s：得到 (%q, %v)，想要 (%q, %v)", c.name, got, ok, c.want, c.ok)
		}
	}
}
