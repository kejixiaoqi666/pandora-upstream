// Package authn 定义已登录的主体及其在 ctx 里的存取。由 auth 模块的鉴权中间件写入，其他模块只读。
package authn

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// 两个域的 audience。
const (
	AudiencePublic = "public"
	AudienceAdmin  = "admin"
)

// Principal 是通过鉴权的请求主体。
type Principal struct {
	UserID    uuid.UUID
	SessionID string
	Audience  string
	AMR       []string
	// ExpiresAt 是本次请求所用访问令牌的过期时刻；长连接（SSE）据此到点断开重新鉴权。
	ExpiresAt time.Time
	// TokenScope 非空表示这次请求是 AI 运维令牌（MCP）发起的，值是令牌的范围（ScopeRead / ScopeWrite / ScopeSupport）；
	// 这时 SessionID 为空。登录会话恒为空串。后台引擎上的令牌闸按它限方法与路由。
	TokenScope string
}

// AI 运维令牌的范围。
const (
	// ScopeRead 只能读：GET 与少数只读的 POST。
	ScopeRead = "read"
	// ScopeWrite 读写都能做（照样有一律不放给令牌的路由）。
	ScopeWrite = "write"
	// ScopeSupport 给客服 AI：只能经 MCP 列、读、回复工单和转人工；别的后台接口一律不行。
	ScopeSupport = "support"
)

type key struct{}

// With 把主体放进 ctx。
func With(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, key{}, p)
}

// From 取 ctx 里的主体；未登录时 ok 为 false。
func From(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(key{}).(Principal)
	return p, ok
}

// Set 把主体写进 gin 请求的 ctx，供后续中间件与处理器读取。
func Set(c *gin.Context, p Principal) {
	c.Request = c.Request.WithContext(With(c.Request.Context(), p))
}

// FromGin 取 gin 请求里的主体。
func FromGin(c *gin.Context) (Principal, bool) {
	return From(c.Request.Context())
}
