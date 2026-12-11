// Package handler 是 clientlog 模块的 HTTP 层：用户端与后台各一个前端报错上报口 POST /v1/client-errors。
// 同一个口也收「用户碰壁」（source=notice）：用户落到了「不能这样操作」「这单没有付成」一类提示页，name 是提示的代号。
//
// 不要求登录（登录页、会话恢复里崩了也要能报）。限流用应用自己的 Redis 限流（不靠 nginx）：
// 每个 IP 每分钟 10 条，全站每分钟 600 条封顶，Redis 不可用时拒绝（严格模式），免得被刷爆日志。
package handler

import (
	"context"
	"net/http"
	"regexp"
	"time"

	"github.com/aegispanel/aegis/internal/module/clientlog/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
	"github.com/gin-gonic/gin"
)

// 上报体上限：正常一条（截好的消息与十几行栈）远小于它。
const maxBodyBytes = 16 << 10

// 限流：单个 IP 每分钟、全站每分钟。
const (
	perIPPerMin  = 10
	globalPerMin = 600
)

// noticeKindRe 是提示代号的样子（如 checkout.sub_gone.renew）：代号是每小时报错分组的归类键，
// 只收这种固定形状的短串，浏览器塞不进任意文本。
var noticeKindRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,23}(?:\.[a-z0-9_]{1,24}){1,3}$`)

// Recorder 是 handler 用到的 service 方法；*service.Service 实现它。
type Recorder interface {
	Record(ctx context.Context, r service.Report)
}

var _ Recorder = (*service.Service)(nil)
var _ route.Module = (*Handler)(nil)

// Handler 是 clientlog 模块的 HTTP 入口。
type Handler struct {
	svc Recorder
	lim *ratelimit.Limiter
}

// New 构造 Handler；lim 为 nil 时（单测）不限流。
func New(svc Recorder, lim *ratelimit.Limiter) *Handler {
	return &Handler{svc: svc, lim: lim}
}

// clientErrorRequest 是一次上报的请求体；各字段的长度上限只为挡超大请求，写日志前 service 还会再截短、脱敏。
type clientErrorRequest struct {
	Source  string `json:"source" binding:"required,oneof=root shell screen error unhandledrejection boot notice"`
	Name    string `json:"name" binding:"max=200"`
	Message string `json:"message" binding:"max=2000"`
	Stack   string `json:"stack" binding:"max=8000"`
	Page    string `json:"page" binding:"max=500"`
	// Probe 是启动哨兵的能力探测（source=boot 才带）：一串 0/1，形状由 service 核，不合的丢掉。
	Probe string `json:"probe" binding:"max=32"`
}

// RegisterPublic 注册用户端的上报口。
func (h *Handler) RegisterPublic(v1 *gin.RouterGroup, _ route.Kit) {
	v1.POST("/client-errors", h.limit("customer"), h.report("customer"))
}

// RegisterAdmin 注册后台的上报口。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, _ route.Kit) {
	v1.POST("/client-errors", h.limit("admin"), h.report("admin"))
}

// limit 先按 IP、再按全站计数；两个入口各算各的。
func (h *Handler) limit(app string) gin.HandlerFunc {
	if h.lim == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return h.lim.Middleware(
		ratelimit.Dimension{Rule: ratelimit.FixedWindow("client_error_ip_"+app, perIPPerMin, time.Minute).StrictMode(), Key: ratelimit.ByIP},
		ratelimit.Dimension{Rule: ratelimit.FixedWindow("client_error_all_"+app, globalPerMin, time.Minute).StrictMode(), Key: func(*gin.Context) (string, bool) { return "all", true }},
	)
}

func (h *Handler) report(app string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes)
		var req clientErrorRequest
		if err := httpx.BindJSON(c, &req); err != nil {
			httpx.Fail(c, err)
			return
		}
		if req.Source == service.SourceNotice && !noticeKindRe.MatchString(req.Name) {
			httpx.Fail(c, errs.Invalid(map[string]string{"name": "提示代号格式不对"}))
			return
		}
		h.svc.Record(c.Request.Context(), service.Report{
			App:     app,
			Source:  req.Source,
			Name:    req.Name,
			Message: req.Message,
			Stack:   req.Stack,
			Page:    req.Page,
			Probe:   req.Probe,
		})
		httpx.NoContent(c)
	}
}
