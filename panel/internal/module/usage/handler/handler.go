// Package handler 是 usage 模块的 HTTP 层：后台看一份订阅的流量历史（路径沿用 node 时期的 /v1/subscriptions/:id/traffic）。
package handler

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/usage/service"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// Service 是 handler 用到的 usage service 方法；*service.Service 实现它。
type Service interface {
	SubscriptionTraffic(ctx context.Context, subID uuid.UUID) (service.TrafficHistory, error)
}

// Handler 是 usage 模块的路由集合。
type Handler struct {
	svc Service
}

// New 构造 Handler。
func New(svc Service) *Handler { return &Handler{svc: svc} }

// RegisterPublic 用户端没有 usage 的路由。
func (h *Handler) RegisterPublic(*gin.RouterGroup, route.Kit) {}

// RegisterAdmin 注册后台路由。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/subscriptions/:id/traffic", k.RequireAuth, h.subscriptionTraffic)
}
