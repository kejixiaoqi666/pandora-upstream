package service

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// 工单状态只有两种（迁移 00162）：未解决与已解决。关闭（用户、客服、撤回、自动）都是已解决，原因记在 closed_reason；
// 升级不是状态，只看 escalated_at。
const (
	StatusOpen     = "open"
	StatusResolved = "resolved"
)

// StatusActionEscalate 是后台「改状态」接口里的升级动作：不改状态（仍是未解决，已解决的会重新打开），只记升级时间并把优先级提到至少 high。
const StatusActionEscalate = "escalated"

// 优先级。
const (
	PriorityLow    = "low"
	PriorityNormal = "normal"
	PriorityHigh   = "high"
	PriorityUrgent = "urgent"
)

// 关闭原因。
const (
	ClosedByUser    = "user_closed"
	ClosedWithdrawn = "withdrawn"
	ClosedByAgent   = "agent_closed"
	ClosedAuto      = "auto_closed" // 未解决的工单到了后台填的小时数没有新消息，定时任务自动标为已解决
)

// 消息作者类型。
const (
	AuthorUser   = "user"
	AuthorAgent  = "agent"
	AuthorSystem = "system"
)

// AutoReplyPrefix 是新工单自动回复的正文开头。自动回复是系统消息（不算客服回复：不停首次响应计时、不改「待处理」），
// 靠这个开头与别的系统消息区分；两端前端按它画成一条完整的消息，改这里要同步 screens/tickets/logic.ts。
const AutoReplyPrefix = "自动回复："

// 审计动作与资源类型。
const (
	ActionCreate          = "ticket.create"
	ActionReply           = "ticket.reply"
	ActionClose           = "ticket.close"
	ActionAutoClose       = "ticket.auto_closed"
	ActionWithdraw        = "ticket.withdraw"
	ActionMessageEdit     = "ticket.message_edit"
	ActionMessageWithdraw = "ticket.message_withdraw"
	ActionStatusChange    = "ticket.status_change"
	ActionSLAEscalate     = "ticket.sla_escalate"
	ActionMacroSaved      = "ticket_macro.saved"
	ActionMacroDeleted    = "ticket_macro.deleted"

	ResourceTicket = "ticket"
	ResourceMacro  = "ticket_macro"
)

// 业务上限。
const (
	// UserListLimit 是用户端「我的工单」最多返回的条数
	UserListLimit = 100
	// EscalateBatch 是一轮 SLA 升级最多处理的工单数
	EscalateBatch = 500
	// emailSearchLimit 是队列按邮箱搜索时最多匹配的用户数
	emailSearchLimit = 200
)

// 业务错误。
var (
	ErrTicketNotFound     = errs.Newf(errs.NotFound, "工单不存在")
	ErrMacroNotFound      = errs.Newf(errs.NotFound, "快捷回复不存在")
	ErrAlreadyClosed      = errs.Newf(errs.Conflict, "这个工单已经解决了")
	ErrAgentReplied       = errs.Newf(errs.Conflict, "客服已经回复过这个工单，不能再撤回。如果问题已解决，请直接标为已解决")
	ErrStatusConflict     = errs.Newf(errs.Conflict, "工单状态已变化，请刷新后重试")
	ErrWaitForAgent       = errs.Newf(errs.Conflict, "请等客服回复后再继续发送")
	ErrMessageNotFound    = errs.Newf(errs.NotFound, "消息不存在")
	ErrMessageNotEditable = errs.Newf(errs.Conflict, "这条消息不能编辑")
	ErrMessageWithdrawn   = errs.Newf(errs.Conflict, "这条消息已经撤回")
	ErrMessageVersion     = errs.Newf(errs.Conflict, "消息已经被修改，请刷新后重试")
)

// errTooManyOpen 是已打开的工单达到上限（后台「工单设置」里的每人同时打开的工单上限）。
func errTooManyOpen(open int64) error {
	return errs.Newf(errs.Conflict, fmt.Sprintf("您有 %d 个进行中的工单，请先处理完再提交新的", open))
}

// Category 是一个工单分类。
type Category struct {
	Code string
	Name string
}

// OrderRef 是工单关联的订单。
type OrderRef struct {
	ID      uuid.UUID
	OrderNo string
}

// Ticket 是工单的列表行（用户端与后台共用；标「后台」的字段只在后台填）。
type Ticket struct {
	ID           uuid.UUID
	TicketNo     string
	Subject      string
	Category     string
	Priority     string
	Status       string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	ResolvedAt   *time.Time
	MessageCount int
	LastReplyAt  time.Time
	ClosedReason *string
	// RelatedOrder 只在详情里填
	RelatedOrder *OrderRef

	// 后台
	UserID              uuid.UUID
	UserEmail           string
	SLAFirstResponseDue time.Time
	SLAResolutionDue    time.Time
	FirstRespondedAt    *time.Time
	EscalatedAt         *time.Time
	// SLABreached 首次响应已超时、还没响应、未解决
	SLABreached bool
	// LastMessageAuthorKind 是最后一条非系统消息的作者类型，没有时为空串（后台队列与用户端列表填）
	LastMessageAuthorKind string
	// UserActivePlan 是提单人当前生效订阅的套餐名，没有为 nil
	UserActivePlan *string
	// CreatedIP 是提单时的来源 IP（只后台详情填；审计里没有或解不开为空串）
	CreatedIP string
}

// Message 是一条工单消息。
type Message struct {
	ID         uuid.UUID
	AuthorKind string
	// AuthorName 用户端：用户消息是用户自己的显示名，客服与系统为 nil；后台：作者的显示名
	AuthorName *string
	Edited     bool
	Withdrawn  bool
	Version    int
	Body       string
	CreatedAt  time.Time
	// Attachments 是随这条消息发出的图片（永不为 nil）
	Attachments []Attachment
}

// TicketDetail 是工单详情：列表行加上消息（永不为 nil）。
type TicketDetail struct {
	Ticket
	Messages []Message
	// ReplyBlocked 用户端：开了「须等客服回复」且最后一条公开消息是用户自己的，回复框要禁用（只用户端详情填）
	ReplyBlocked bool
	// WithHuman 后台：工单交给了人工（最后一次手动改状态是「已升级」），只后台详情填
	WithHuman bool
	// AwaitingReplyTo 后台：等客服回复的那条用户消息；不用回时为 nil（awaitingReply），只后台详情填
	AwaitingReplyTo *uuid.UUID
}

// Macro 是一条快捷回复。
type Macro struct {
	ID        uuid.UUID
	Title     string
	Body      string
	SortOrder int
	UpdatedAt time.Time
}

// MacroInput 是新建或覆盖快捷回复的输入。
type MacroInput struct {
	Title     string
	Body      string
	SortOrder int
}

// ReplyFunc 由 handler 提供：把成功响应编码好，service 在业务事务里用它完成幂等认领；nil 时不完成。
type ReplyFunc func() (idemsvc.Response, error)

// CreateInput 是用户端建单的输入。Subject 为空时取正文首行；Category 必填（五类之一，空回 422）。
type CreateInput struct {
	Subject  string
	Category string
	Body     string
	OrderID  *uuid.UUID
	// AttachmentIDs 是建单前暂存的图片（UploadAttachment 不带工单上传的）
	AttachmentIDs []uuid.UUID
	// Reply 把建好的工单编码成响应（201），nil 时不完成幂等认领
	Reply func(Ticket) (idemsvc.Response, error)
}

// QueueFilter 是后台队列的筛选。
type QueueFilter struct {
	Statuses     []string
	Priority     string
	Category     string
	Query        string
	OnlyBreached bool
	// AwaitingAgent 只取未解决且等客服处理的（前端「待处理」，handler 的 awaiting_agent=1）
	AwaitingAgent bool
	// Recent 按最后一条消息时间倒序（前端 sort=recent）
	Recent bool
	Limit  int
	Offset int
}

// 回复来源。
const (
	SourceTelegram = "telegram"
)

// AgentReplyInput 是客服回复。
type AgentReplyInput struct {
	TicketID uuid.UUID
	Body     string
	// AttachmentIDs 是这位客服传在这张工单上、还没发出的图片（AdminUploadAttachment 上传的）
	AttachmentIDs []uuid.UUID
	// Source 是回复来源：空串是后台，"telegram" 是在 Telegram 管理员群组里回复；非空时写进审计 data 的 via
	Source string
	// ExpectReplyTo 非空时只在工单仍等着回复这条用户消息时才回（checkAwaiting），否则 ErrStatusConflict
	ExpectReplyTo *uuid.UUID
	Reply         ReplyFunc
}

type MessageMutationInput struct {
	TicketID  uuid.UUID
	MessageID uuid.UUID
	Body      string
	Version   int
	Reply     ReplyFunc
}

// MessageWithdrawInput 是客服撤回消息的输入。
type MessageWithdrawInput struct {
	TicketID  uuid.UUID
	MessageID uuid.UUID
	Version   int
	Reply     ReplyFunc
}

// StatusInput 是客服改状态；Reason 可空。
type StatusInput struct {
	TicketID uuid.UUID
	Status   string
	Reason   string
	// ExpectReplyTo 同 AgentReplyInput：非空时只在工单仍等着回复这条用户消息时才改
	ExpectReplyTo *uuid.UUID
	Reply         ReplyFunc
}
