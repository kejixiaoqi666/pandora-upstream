package handler

import (
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	"github.com/aegispanel/aegis/internal/module/support/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ---------------------------------------------------------------------------
// 请求
// ---------------------------------------------------------------------------

type createRequest struct {
	Subject       string   `json:"subject"`
	Category      string   `json:"category"`
	Body          string   `json:"body"`
	OrderID       string   `json:"order_id"`
	AttachmentIDs []string `json:"attachment_ids"`
}

func (r createRequest) orderID() (*uuid.UUID, error) {
	raw := strings.TrimSpace(r.OrderID)
	if raw == "" {
		return nil, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, errs.Invalid(map[string]string{"order_id": "订单不存在"})
	}
	return &id, nil
}

type bodyRequest struct {
	Body          string   `json:"body"`
	AttachmentIDs []string `json:"attachment_ids"`
}

type withdrawRequest struct {
	Reason string `json:"reason"`
}

type agentReplyRequest struct {
	Body          string   `json:"body"`
	AttachmentIDs []string `json:"attachment_ids"`
	// ExpectReplyTo 选填：给了就只在工单仍等着回复这条用户消息时才回，否则 409（AI 客服用，后台页面不传）
	ExpectReplyTo string `json:"expect_reply_to"`
}

type messageEditRequest struct {
	Body    string `json:"body"`
	Version int    `json:"version"`
}

type messageWithdrawRequest struct {
	Version int `json:"version"`
}

type statusRequest struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
	// ExpectReplyTo 同 agentReplyRequest
	ExpectReplyTo string `json:"expect_reply_to"`
}

type macroRequest struct {
	Title     string `json:"title"`
	Body      string `json:"body"`
	SortOrder int    `json:"sort_order"`
}

// ---------------------------------------------------------------------------
// 响应
// ---------------------------------------------------------------------------

type orderRefDTO struct {
	ID      string `json:"id"`
	OrderNo string `json:"order_no"`
}

type ticketRowDTO struct {
	ID           string       `json:"id"`
	TicketNo     string       `json:"ticket_no"`
	Subject      string       `json:"subject"`
	Category     string       `json:"category"`
	Priority     string       `json:"priority"`
	Status       string       `json:"status"`
	CreatedAt    time.Time    `json:"created_at"`
	UpdatedAt    time.Time    `json:"updated_at"`
	ResolvedAt   *time.Time   `json:"resolved_at"`
	MessageCount int          `json:"message_count"`
	LastReplyAt  time.Time    `json:"last_reply_at"`
	ClosedReason *string      `json:"closed_reason"`
	RelatedOrder *orderRefDTO `json:"related_order"`
}

// myTicketRowDTO 是「我的工单」列表的一行：比公共字段多最后一条非系统消息的作者类型，用户端据此标「客服已回复」。
type myTicketRowDTO struct {
	ticketRowDTO
	LastMessageAuthorKind string `json:"last_message_author_kind"`
}

type customerMessageDTO struct {
	Edited      bool            `json:"edited"`
	Withdrawn   bool            `json:"withdrawn"`
	Version     int             `json:"version"`
	ID          string          `json:"id"`
	AuthorKind  string          `json:"author_kind"`
	AuthorName  *string         `json:"author_name"`
	Body        string          `json:"body"`
	Attachments []attachmentDTO `json:"attachments"`
	CreatedAt   time.Time       `json:"created_at"`
}

type customerDetailDTO struct {
	ticketRowDTO
	ReplyBlocked bool                 `json:"reply_blocked"`
	Messages     []customerMessageDTO `json:"messages"`
}

type adminTicketDTO struct {
	ID                    string       `json:"id"`
	TicketNo              string       `json:"ticket_no"`
	Subject               string       `json:"subject"`
	Category              string       `json:"category"`
	Priority              string       `json:"priority"`
	Status                string       `json:"status"`
	CreatedAt             time.Time    `json:"created_at"`
	UpdatedAt             time.Time    `json:"updated_at"`
	ResolvedAt            *time.Time   `json:"resolved_at"`
	UserID                string       `json:"user_id"`
	UserEmail             string       `json:"user_email"`
	SLAFirstResponseDue   time.Time    `json:"sla_first_response_due"`
	SLAResolutionDue      time.Time    `json:"sla_resolution_due"`
	FirstRespondedAt      *time.Time   `json:"first_responded_at,omitempty"`
	EscalatedAt           *time.Time   `json:"escalated_at,omitempty"`
	SLABreached           bool         `json:"sla_breached,omitempty"`
	LastMessageAuthorKind string       `json:"last_message_author_kind,omitempty"`
	UserActivePlan        *string      `json:"user_active_plan,omitempty"`
	MessageCount          int          `json:"message_count"`
	LastReplyAt           time.Time    `json:"last_reply_at"`
	ClosedReason          *string      `json:"closed_reason"`
	RelatedOrder          *orderRefDTO `json:"related_order"`
}

type adminMessageDTO struct {
	Edited      bool            `json:"edited"`
	Withdrawn   bool            `json:"withdrawn"`
	Version     int             `json:"version"`
	ID          string          `json:"id"`
	AuthorKind  string          `json:"author_kind"`
	AuthorName  *string         `json:"author_name"`
	Body        string          `json:"body"`
	Attachments []attachmentDTO `json:"attachments"`
	CreatedAt   time.Time       `json:"created_at"`
}

type adminDetailDTO struct {
	adminTicketDTO
	CreatedIP string            `json:"created_ip,omitempty"`
	Messages  []adminMessageDTO `json:"messages"`
	// WithHuman 交给了人工（最后一次手动改状态是「已升级」）；AwaitingReplyTo 是等客服回复的那条用户消息，不用回时为 null
	WithHuman       bool    `json:"with_human"`
	AwaitingReplyTo *string `json:"awaiting_reply_to"`
}

type queueResponse struct {
	Tickets []adminTicketDTO `json:"tickets"`
	Total   int64            `json:"total"`
}

type macroDTO struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	SortOrder int       `json:"sort_order"`
	UpdatedAt time.Time `json:"updated_at"`
}

type macrosResponse struct {
	Macros []macroDTO `json:"macros"`
}

type macroSavedResponse struct {
	ID string `json:"id"`
}

type categoryDTO struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type categoriesResponse struct {
	Categories []categoryDTO `json:"categories"`
	// Notice 是新建工单表单顶部的自查提示（后台工单设置里填）；空串不显示。随分类一起下发，建单页不用多一次请求。
	Notice string `json:"notice"`
}

type myTicketsResponse struct {
	Tickets []myTicketRowDTO `json:"tickets"`
}

type okResponse struct {
	OK bool `json:"ok"`
}

type escalatedResponse struct {
	Escalated int `json:"escalated"`
}

type withdrawnResponse struct {
	Withdrawn bool `json:"withdrawn"`
}

// ---------------------------------------------------------------------------
// 转换
// ---------------------------------------------------------------------------

func orderRefFrom(r *service.OrderRef) *orderRefDTO {
	if r == nil {
		return nil
	}
	return &orderRefDTO{ID: r.ID.String(), OrderNo: r.OrderNo}
}

func ticketRowFrom(t service.Ticket) ticketRowDTO {
	return ticketRowDTO{
		ID: t.ID.String(), TicketNo: t.TicketNo, Subject: t.Subject, Category: t.Category,
		Priority: t.Priority, Status: t.Status, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		ResolvedAt: t.ResolvedAt, MessageCount: t.MessageCount, LastReplyAt: t.LastReplyAt,
		ClosedReason: t.ClosedReason, RelatedOrder: orderRefFrom(t.RelatedOrder),
	}
}

func customerDetailFrom(d service.TicketDetail) customerDetailDTO {
	out := customerDetailDTO{
		ticketRowDTO: ticketRowFrom(d.Ticket),
		ReplyBlocked: d.ReplyBlocked,
		Messages:     make([]customerMessageDTO, 0, len(d.Messages)),
	}
	for _, m := range d.Messages {
		out.Messages = append(out.Messages, customerMessageDTO{
			ID: m.ID.String(), AuthorKind: m.AuthorKind, AuthorName: m.AuthorName,
			Body: m.Body, CreatedAt: m.CreatedAt, Attachments: attachmentsFrom(m.Attachments),
			Edited: m.Edited, Withdrawn: m.Withdrawn, Version: m.Version,
		})
	}
	return out
}

func adminTicketFrom(t service.Ticket) adminTicketDTO {
	out := adminTicketDTO{
		ID: t.ID.String(), TicketNo: t.TicketNo, Subject: t.Subject, Category: t.Category,
		Priority: t.Priority, Status: t.Status, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt,
		ResolvedAt: t.ResolvedAt, UserID: t.UserID.String(), UserEmail: t.UserEmail,
		SLAFirstResponseDue: t.SLAFirstResponseDue, SLAResolutionDue: t.SLAResolutionDue,
		MessageCount: t.MessageCount, LastReplyAt: t.LastReplyAt,
		ClosedReason: t.ClosedReason, RelatedOrder: orderRefFrom(t.RelatedOrder),
	}
	if t.FirstRespondedAt != nil {
		out.FirstRespondedAt = t.FirstRespondedAt
	}
	if t.EscalatedAt != nil {
		out.EscalatedAt = t.EscalatedAt
	}
	if t.SLABreached {
		out.SLABreached = true
	}
	if t.LastMessageAuthorKind != "" {
		out.LastMessageAuthorKind = t.LastMessageAuthorKind
	}
	if t.UserActivePlan != nil {
		out.UserActivePlan = t.UserActivePlan
	}
	return out
}

func adminDetailFrom(d service.TicketDetail) adminDetailDTO {
	out := adminDetailDTO{adminTicketDTO: adminTicketFrom(d.Ticket), CreatedIP: d.CreatedIP, Messages: make([]adminMessageDTO, 0, len(d.Messages)),
		WithHuman: d.WithHuman}
	if d.AwaitingReplyTo != nil {
		s := d.AwaitingReplyTo.String()
		out.AwaitingReplyTo = &s
	}
	for _, m := range d.Messages {
		out.Messages = append(out.Messages, adminMessageDTO{
			ID: m.ID.String(), AuthorKind: m.AuthorKind, AuthorName: m.AuthorName,
			Body: m.Body, CreatedAt: m.CreatedAt, Attachments: attachmentsFrom(m.Attachments),
			Edited: m.Edited, Withdrawn: m.Withdrawn, Version: m.Version,
		})
	}
	return out
}

func macrosFrom(rows []service.Macro) macrosResponse {
	out := macrosResponse{Macros: make([]macroDTO, 0, len(rows))}
	for _, m := range rows {
		out.Macros = append(out.Macros, macroDTO{
			ID: m.ID.String(), Title: m.Title, Body: m.Body, SortOrder: m.SortOrder, UpdatedAt: m.UpdatedAt,
		})
	}
	return out
}

func categoriesFrom(rows []service.Category, notice string) categoriesResponse {
	out := categoriesResponse{Categories: make([]categoryDTO, 0, len(rows)), Notice: notice}
	for _, c := range rows {
		out.Categories = append(out.Categories, categoryDTO{Code: c.Code, Name: c.Name})
	}
	return out
}

func okReply() (idemsvc.Response, error) {
	return idemsvc.JSON(http.StatusOK, okResponse{OK: true})
}

func createReply(t service.Ticket) (idemsvc.Response, error) {
	return idemsvc.JSON(http.StatusCreated, ticketRowFrom(t))
}

func escalateReply(n int) (idemsvc.Response, error) {
	return idemsvc.JSON(http.StatusOK, escalatedResponse{Escalated: n})
}

// attachmentDTO 是一张图片附件（不含字节；字节经下载接口按 id 取）。
type attachmentDTO struct {
	ID          string `json:"id"`
	Mime        string `json:"mime"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	Size        int    `json:"size"`
	ThumbWidth  int    `json:"thumb_width"`
	ThumbHeight int    `json:"thumb_height"`
}

type uploadResponse struct {
	attachmentDTO
	Remaining int `json:"remaining"`
}

func attachmentFrom(a service.Attachment) attachmentDTO {
	return attachmentDTO{ID: a.ID.String(), Mime: a.Mime, Width: a.Width, Height: a.Height, Size: a.Size,
		ThumbWidth: a.ThumbWidth, ThumbHeight: a.ThumbHeight}
}

func attachmentsFrom(rows []service.Attachment) []attachmentDTO {
	out := make([]attachmentDTO, 0, len(rows))
	for _, a := range rows {
		out = append(out, attachmentFrom(a))
	}
	return out
}
