package app

import (
	"fmt"
	"runtime/debug"

	"github.com/spf13/cobra"
)

// 发版元数据（批 8.3）：正式包用 -buildvcs=false 编（为了逐字节可复现），Go build info 里没有提交号，
// 诊断摘要的「构建提交」就只能写「未记录」。发版脚本经 -ldflags 注入这两个值：
//
//	-X github.com/aegispanel/aegis/internal/app.buildVersion=<版本号>
//	-X github.com/aegispanel/aegis/internal/app.buildCommit=<完整提交号>
//
// 本地 go build / go run 不注入时回落到 build info 的 vcs.revision。
var (
	buildVersion string
	buildCommit  string
)

// buildIdentity 返回版本号与构建提交，拿不到的为空串（不是发版脚本构建、又没有 vcs 信息时）。
func buildIdentity() (version, commit string) {
	var settings []debug.BuildSetting
	if bi, ok := debug.ReadBuildInfo(); ok {
		settings = bi.Settings
	}
	if rev, _, ok := buildRevision(buildCommit, settings); ok {
		commit = rev
	}
	return buildVersion, commit
}

// newVersionCmd 打印版本号与构建提交，不读配置、不连库。
func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "打印版本号与构建提交",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			version, commit := buildIdentity()
			if version == "" {
				version = "未记录"
			}
			if commit == "" {
				commit = "未记录"
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "pandora %s\n提交 %s\n", version, commit)
			return err
		},
	}
}

// buildRevision 返回构建提交与来源；都拿不到时 ok 为 false。
func buildRevision(injected string, settings []debug.BuildSetting) (rev, source string, ok bool) {
	if injected != "" {
		return injected, "发版脚本注入（-ldflags -X）", true
	}
	for _, s := range settings {
		if s.Key == "vcs.revision" && s.Value != "" {
			return s.Value, "Go build info / vcs.revision", true
		}
	}
	return "未记录（构建未注入提交号）", "发版脚本注入或 Go build info", false
}

// appBuildTag 返回供订阅 ETag 使用的构建版本标识：发版版本号 + 提交号（优先发版注入，回落到 vcs.revision）。
func appBuildTag() string {
	var settings []debug.BuildSetting
	if bi, ok := debug.ReadBuildInfo(); ok {
		settings = bi.Settings
	}
	rev, _, _ := buildRevision(buildCommit, settings)
	return buildVersion + "@" + rev
}
