// Package handler 是 support 模块的 HTTP 层：用户端的工单（分类、列表、详情、建单、回复、关闭、撤回）与后台的工单队列、详情、回复、改状态、SLA 升级、快捷回复。
package handler

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/module/support/service"
	"github.com/aegispanel/aegis/internal/pkg/authn"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/httpx"
	"github.com/aegispanel/aegis/internal/pkg/ratelimit"
	"github.com/aegispanel/aegis/internal/pkg/route"
)

// Service 是 handler 用到的 support service 方法；*service.Service 实现它。
type Service interface {
	Categories() []service.Category
	FormNotice(ctx context.Context) string
	Create(ctx context.Context, in service.CreateInput) (service.Ticket, error)
	MyTickets(ctx context.Context) ([]service.Ticket, error)
	MyTicket(ctx context.Context, id uuid.UUID) (service.TicketDetail, error)
	UserReply(ctx context.Context, id uuid.UUID, body string, attachmentIDs []uuid.UUID, reply service.ReplyFunc) error
	UploadAttachment(ctx context.Context, ticketID *uuid.UUID, raw []byte) (service.Upload, error)
	AdminUploadAttachment(ctx context.Context, ticketID uuid.UUID, raw []byte) (service.Upload, error)
	MyAttachment(ctx context.Context, ticketID, attID uuid.UUID, thumb bool) (service.AttachmentBlob, error)
	AdminAttachment(ctx context.Context, ticketID, attID uuid.UUID, thumb bool) (service.AttachmentBlob, error)
	UserClose(ctx context.Context, id uuid.UUID, reply service.ReplyFunc) error
	Withdraw(ctx context.Context, id uuid.UUID, reason string) error
	Queue(ctx context.Context, f service.QueueFilter) ([]service.Ticket, int64, error)
	AdminTicket(ctx context.Context, id uuid.UUID) (service.TicketDetail, error)
	AgentReply(ctx context.Context, in service.AgentReplyInput) error
	EditMessage(ctx context.Context, in service.MessageMutationInput) error
	WithdrawMessage(ctx context.Context, in service.MessageWithdrawInput) error
	SetStatus(ctx context.Context, in service.StatusInput) error
	EscalateOverdue(ctx context.Context, reply func(int) (idemsvc.Response, error)) (int, error)
	ListMacros(ctx context.Context) ([]service.Macro, error)
	SaveMacro(ctx context.Context, id *uuid.UUID, in service.MacroInput) (uuid.UUID, error)
	DeleteMacro(ctx context.Context, id uuid.UUID) error
}

var _ Service = (*service.Service)(nil)
var _ route.Module = (*Handler)(nil)

// 幂等作用域。
const (
	ScopeCreate          = "support_ticket_create"
	ScopeUserReply       = "support_ticket_user_reply"
	ScopeUserClose       = "support_ticket_user_close"
	ScopeAgentReply      = "admin_ticket_reply"
	ScopeMessageEdit     = "admin_ticket_message_edit"
	ScopeMessageWithdraw = "admin_ticket_message_withdraw"
	ScopeStatus          = "admin_ticket_status"
	ScopeEscalate        = "admin_ticket_escalate"
)

// CreatePerHour 是用户端建单按账号每小时上限。
const CreatePerHour = 10

// Handler 是 support 模块的 HTTP 入口。
type Handler struct {
	svc Service
	lim *ratelimit.Limiter
}

// New 构造 Handler；lim 为 nil 时不限流（只用于测试）。
func New(svc Service, lim *ratelimit.Limiter) *Handler { return &Handler{svc: svc, lim: lim} }

// RegisterPublic 注册用户端路由。
func (h *Handler) RegisterPublic(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/support/categories", k.RequireAuth, h.categories)
	v1.GET("/support/tickets", k.RequireAuth, h.myTickets)
	v1.GET("/support/tickets/:id", k.RequireAuth, h.myTicket)
	// 建单限流不挂成中间件：在 create 里输入校验通过后才占名额（admitCreate）
	v1.POST("/support/tickets", k.RequireAuth, k.Idempotency(ScopeCreate), h.create)
	v1.POST("/support/tickets/:id/reply", k.RequireAuth, k.Idempotency(ScopeUserReply), h.userReply)
	v1.POST("/support/tickets/:id/close", k.RequireAuth, k.Idempotency(ScopeUserClose), h.userClose)
	v1.POST("/support/tickets/:id/withdraw", k.RequireAuth, h.withdraw)
	v1.POST("/support/attachments", k.RequireAuth, h.limitUpload(), h.stageAttachment)
	v1.POST("/support/tickets/:id/attachments", k.RequireAuth, h.limitUpload(), h.uploadAttachment)
	v1.GET("/support/tickets/:id/attachments/:aid", k.RequireAuth, h.myAttachment)
}

// RegisterAdmin 注册后台路由。
func (h *Handler) RegisterAdmin(v1 *gin.RouterGroup, k route.Kit) {
	v1.GET("/tickets", k.RequireAuth, h.queue)
	v1.GET("/tickets/:id", k.RequireAuth, h.adminTicket)
	v1.GET("/tickets/:id/attachments/:aid", k.RequireAuth, h.adminAttachment)
	v1.POST("/tickets/:id/attachments", k.RequireAuth, h.limitUpload(), h.adminUploadAttachment)
	v1.POST("/tickets/escalate", k.RequireAuth, k.Idempotency(ScopeEscalate), h.escalate)
	v1.POST("/tickets/:id/reply", k.RequireAuth, k.Idempotency(ScopeAgentReply), h.agentReply)
	v1.PATCH("/tickets/:id/messages/:message_id", k.RequireAuth, k.Idempotency(ScopeMessageEdit), h.editMessage)
	v1.POST("/tickets/:id/messages/:message_id/withdraw", k.RequireAuth, k.Idempotency(ScopeMessageWithdraw), h.withdrawMessage)
	v1.POST("/tickets/:id/status", k.RequireAuth, k.Idempotency(ScopeStatus), h.setStatus)
	v1.GET("/ticket-macros", k.RequireAuth, h.listMacros)
	v1.POST("/ticket-macros", k.RequireAuth, h.saveMacro)
	v1.POST("/ticket-macros/:id", k.RequireAuth, h.saveMacro)
	v1.DELETE("/ticket-macros/:id", k.RequireAuth, h.deleteMacro)
}

// createRule 是按登录账号的建单限流规则。
var createRule = ratelimit.FixedWindow("ticket_create", CreatePerHour, time.Hour)

// admitCreate 占一次建单名额。只在输入校验（绑定与 service.ValidateCreate）通过之后调：
// 输入不合法的请求不碰库、没有副作用，不占名额；要查库的检查（订单归属、图片、未结上限）在这之后，失败照样占名额。
// 排在幂等之后：超限的 429 不是 2xx，幂等键会被释放，过了窗口用原键重试即可；重放已完成的键不再占名额。
func (h *Handler) admitCreate(ctx context.Context) error {
	if h.lim == nil {
		return nil
	}
	p, ok := authn.From(ctx)
	if !ok {
		return errs.New(errs.Unauthorized)
	}
	return h.lim.Allow(ctx, createRule, p.UserID.String())
}

// pathID 解析路径里的 :id；格式不对按不存在处理。
func pathID(c *gin.Context, msg string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.Fail(c, errs.Newf(errs.NotFound, msg))
		return uuid.Nil, false
	}
	return id, true
}
