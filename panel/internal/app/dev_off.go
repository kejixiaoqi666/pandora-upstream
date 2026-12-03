//go:build !dev

package app

// 正式构建（不带 -tags dev，build-release.sh 与 release.yml 出的包都是）没有开发工具：/__dev 接口与 pandora dev 子命令
// 的实现只在带 dev 构建标签的 dev_*.go 里，这里两个空函数让装配代码两种构建都能编译。

import (
	"github.com/gin-gonic/gin"
	"github.com/spf13/cobra"
)

// mountDev 在开发构建里挂 /__dev（dev_routes.go）；正式构建什么都不做。
func mountDev(*runtime, *services, *gin.Engine, *gin.Engine) {}

// addDevCommands 在开发构建里挂 pandora dev（dev_seed.go）；正式构建什么都不做。
func addDevCommands(*cobra.Command, *string) {}
