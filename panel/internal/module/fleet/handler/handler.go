// Package handler 是 fleet 模块的 HTTP 层：后台批量在线升级（POST /v1/servers/upgrade），
// 以及节点端一键安装的公开下载（public 根路径 /pdnd/...）。路径沿用 node 时期。
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/fleet/service"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

var (
	_ route.Module     = (*Handler)(nil)
	_ route.RootModule = (*Handler)(nil)
	_ route.OpsModule  = (*Handler)(nil)
)

// Handler 是 fleet 模块的 HTTP 入口。
type Handler struct {
	svc *service.Service
}

// New 构造 Handler。
func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

// RegisterPublic 用户端 /v1 下没有 fleet 的路由。
func (h *Handler) RegisterPublic(*gin.RouterGroup, route.Kit) {}

// RegisterRoot 注册 public 根路径下的节点端一键安装（/pdnd/...）。
func (h *Handler) RegisterRoot(r gin.IRoutes) { h.registerPdndDist(r) }

// RegisterAdmin 注册后台路由（后台不分权限，挂 RequireAuth；防重试挂 Idempotency，作用域沿用 server_upgrade）。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	v1.POST("/servers/upgrade", k.RequireAuth, k.Idempotency("server_upgrade"), h.upgradeServers)
	v1.POST("/servers/revert", k.RequireAuth, k.Idempotency("server_revert"), h.revertServers)
}

// RegisterOps 把升级与经通道退回再挂到本机运维套接字上（面板机上的 pandora fleet 调），请求与响应同后台。
// 没有登录主体，任务的发起人为空、审计记成系统；重复发起由「同一台机器只有一条未结束任务」挡（in_progress）。
func (h *Handler) RegisterOps(v1 *gin.RouterGroup) {
	v1.POST("/servers/upgrade", h.upgradeServers)
	v1.POST("/servers/revert", h.revertServers)
	v1.POST("/servers/withdraw", h.withdraw)
	// 节点端收敛的设置与结论只在这里（servers_rollout.go），后台没有
	v1.GET("/servers/rollout", h.getRollout)
	v1.PATCH("/servers/rollout", h.patchRollout)
	v1.PUT("/servers/rollout/excluded/:id", h.excludeRollout)
	v1.DELETE("/servers/rollout/excluded/:id", h.includeRollout)
}
