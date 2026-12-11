// Package handler 是 node 模块的 HTTP 层：服务器、节点、权限组、套餐绑池的后台接口（节点端一键安装与在线升级在 fleet）。
// 节点通道不走 HTTP（gRPC，见 grpc/）。
//
// 后台不分权限（docs/architecture.md 第 9 节）：每条路由都挂 k.RequireAuth；
// 防重试的写挂 Idempotency。
package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

var (
	_ route.Module    = (*Handler)(nil)
	_ route.OpsModule = (*Handler)(nil)
)

// Handler 是 node 模块的 HTTP 入口。
type Handler struct {
	svc *service.Service
}

// New 构造 Handler。
func New(svc *service.Service) *Handler { return &Handler{svc: svc} }

// RegisterPublic 用户端 /v1 下没有 node 的路由：独立节点商品列表与购买在 order，我的独立节点与改放在 subscription。
func (h *Handler) RegisterPublic(*gin.RouterGroup, route.Kit) {}

// RegisterAdmin 注册后台路由，各主题在自己的文件里注册。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	h.registerInventory(v1, k)
	h.registerPools(v1, k)
	h.registerIdentity(v1, k)
	h.registerMetrics(v1, k)
	h.registerRouting(v1, k)
	h.registerDevices(v1, k)
	h.registerXB(v1, k)
}

// RegisterOps 把服务器列表再挂到本机运维套接字上（面板机上的 pandora fleet servers 读它定谁能升、升完看结局），响应同后台。
func (h *Handler) RegisterOps(v1 *gin.RouterGroup) {
	v1.GET("/servers", h.listServers)
}
