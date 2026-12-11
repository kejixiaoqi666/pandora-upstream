// Package route 约定业务模块怎么把路由挂到 public / admin 两个 gin 引擎上。
//
// 鉴权、幂等、开关这些路由级中间件由 auth、idempotency、settings 模块实现，
// app 装配时填进 Kit 传给每个模块；模块之间因此不需要 import 彼此的 handler 包。
package route

import "github.com/gin-gonic/gin"

// Kit 是模块注册路由时可用的路由级中间件。
type Kit struct {
	// RequireAuth 要求已登录（本域的会话）。后台不分权限：admin 上它就是「已登录的管理员」。
	RequireAuth gin.HandlerFunc
	// Idempotency 按 Idempotency-Key 头认领；scope 是业务作用域名。
	Idempotency func(scope string) gin.HandlerFunc
	// Switch 要求功能开关打开。
	Switch func(code string) gin.HandlerFunc
	// Guard 是防御中心对网站入口（登录、注册、找回密码等公开接口）的判定；命中且处于拦截模式时直接回拒绝，监控模式只记录。
	// 模块里用 Site()，Guard 没装配（单测）时它是空操作。
	Guard gin.HandlerFunc
}

// Site 返回网站入口的防御中间件；没装配时放行。
func (k Kit) Site() gin.HandlerFunc {
	if k.Guard != nil {
		return k.Guard
	}
	return func(c *gin.Context) { c.Next() }
}

// Module 由每个业务模块的 handler 包实现；不挂某个域就留空实现。
// public 与 admin 都是 /v1 分组。
type Module interface {
	RegisterPublic(v1 *gin.RouterGroup, k Kit)
	RegisterAdmin(v1 *gin.RouterGroup, k Kit)
}

// RootModule 由要在 public 根路径（不在 /v1 下）挂路由的模块另外实现；目前只有订阅拉取
// （订阅地址是两段随机路径，不带 /v1 这类可识别的字样）。
type RootModule interface {
	RegisterRoot(r gin.IRoutes)
}

// OpsModule 由要在本机运维套接字（http.ops.socket）上挂路由的模块另外实现；v1 是那个引擎的 /v1 分组。
// 这个引擎没有登录：连得上套接字（root 与面板账号）就是授权，所以不传 Kit，也不挂 RequireAuth 与按账号认领的幂等。
// 能挂什么由 app 的 TestOpsEngineRoutes 逐条列着，加一条要先改那张表。
type OpsModule interface {
	RegisterOps(v1 *gin.RouterGroup)
}
