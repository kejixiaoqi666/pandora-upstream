package handler

import (
	"github.com/gin-gonic/gin"

	"github.com/aegispanel/aegis/internal/pkg/route"
)

// registerIdentity 注册节点身份与安装令牌的后台路由（全部要登录）。签安装令牌只在服务器页有入口。
func (h *Handler) registerIdentity(v1 *gin.RouterGroup, k route.Kit) {
	v1.POST("/servers/:id/bootstrap-token", k.RequireAuth, k.Idempotency("server_bootstrap_token"), h.issueServerBootstrapToken)
	v1.GET("/servers/:id/instances", k.RequireAuth, h.serverInstances)
	v1.POST("/servers/:id/instances/:instance_id/revoke", k.RequireAuth, h.revokeServerInstance)
	v1.POST("/servers/rotate-proxy-identities", k.RequireAuth, h.rotateServerProxyIdentities)
	v1.GET("/nodes/:id/identity", k.RequireAuth, h.nodeIdentity)
	v1.POST("/nodes/:id/revoke-identity", k.RequireAuth, h.revokeNodeIdentity)
}
