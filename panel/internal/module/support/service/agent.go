package service

import (
	"context"
	"strings"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/support/model"
	"github.com/aegispanel/aegis/internal/module/support/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// 队列分页的缺省与上限。
const (
	queueDefaultLimit = 25
	queueMaxLimit     = 100
)

// Queue 后台工单队列：升级的最前，再按优先级、建单时间；带提单人邮箱与在用套餐。
func (s *Service) Queue(ctx context.Context, f QueueFilter) ([]Ticket, int64, error) {
	if _, err := adminUser(ctx); err != nil {
		return nil, 0, err
	}
	now := s.now()
	rf := repo.QueueFilter{
		Statuses:      f.Statuses,
		Priority:      f.Priority,
		Category:      f.Category,
		Query:         f.Query,
		OnlyBreached:  f.OnlyBreached,
		AwaitingAgent: f.AwaitingAgent,
		Recent:        f.Recent,
		Now:           now,
		Limit:         f.Limit,
		Offset:        f.Offset,
	}
	if rf.Limit <= 0 {
		rf.Limit = queueDefaultLimit
	}
	if rf.Limit > queueMaxLimit {
		rf.Limit = queueMaxLimit
	}
	if rf.Offset < 0 {
		rf.Offset = 0
	}
	if f.Query != "" {
		// 按邮箱搜提单人：identity 给 id，不跨表 JOIN users
		ids, err := s.users.IDsByEmail(ctx, f.Query, emailSearchLimit)
		if err != nil {
			return nil, 0, err
		}
		rf.UserIDs = ids
	}
	rows, total, err := s.repo.Queue(ctx, rf)
	if err != nil {
		return nil, 0, err
	}
	out := make([]Ticket, 0, len(rows))
	for _, r := range rows {
		out = append(out, ticketFromRow(r, now))
	}
	if _, err := s.fillAdmin(ctx, out, nil); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// AdminTicket 后台工单详情：消息带作者显示名。
func (s *Service) AdminTicket(ctx context.Context, id uuid.UUID) (TicketDetail, error) {
	if _, err := adminUser(ctx); err != nil {
		return TicketDetail{}, err
	}
	now := s.now()
	t, ok, err := s.repo.GetTicket(ctx, id, nil)
	if err != nil {
		return TicketDetail{}, err
	}
	if !ok {
		return TicketDetail{}, ErrTicketNotFound
	}
	ms, err := s.repo.Messages(ctx, id)
	if err != nil {
		return TicketDetail{}, err
	}
	view := ticketFrom(t, now)
	view.RelatedOrder = orderRefOf(t)
	if s.ips != nil {
		ip, err := s.ips.ResourceSourceIP(ctx, ActionCreate, ResourceTicket, id)
		if err != nil {
			return TicketDetail{}, err
		}
		view.CreatedIP = ip
	}
	ts := []Ticket{view}
	contacts, err := s.fillAdmin(ctx, ts, authorIDs(ms))
	if err != nil {
		return TicketDetail{}, err
	}
	atts, err := s.attachmentsByMessage(ctx, id)
	if err != nil {
		return TicketDetail{}, err
	}
	return withMessages(ts[0], withAttachments(messagesFrom(ms, contacts, false), atts)), nil
}

// AgentReply 客服公开回复：把工单转回未解决（已解决的即重新打开）、记首次响应并通知提单人。
func (s *Service) AgentReply(ctx context.Context, in AgentReplyInput) error {
	actor, err := adminUser(ctx)
	if err != nil {
		return err
	}
	attIDs, err := normalizeAttachmentIDs(in.AttachmentIDs)
	if err != nil {
		return err
	}
	body, err := normalizeReplyBody(in.Body, len(attIDs) > 0)
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		t, ok, err := s.repo.LockTicket(ctx, in.TicketID, nil)
		if err != nil {
			return err
		}
		if !ok {
			return ErrTicketNotFound
		}
		if !CanTransition(t.Status, StatusOpen) {
			return ErrStatusConflict
		}
		msg := &model.Message{
			TicketID:   t.ID,
			AuthorID:   &actor,
			AuthorKind: AuthorAgent,
			Body:       body,
		}
		if err := s.repo.InsertMessages(ctx, []*model.Message{msg}); err != nil {
			return err
		}
		if err := s.attach(ctx, attIDs, repo.Uploader{ID: actor, Admin: true}, t.ID, msg.ID, false); err != nil {
			return err
		}
		s.messagesAdded(ctx, t.UserID, []*model.Message{msg})
		// 已解决的单被客服回复就重新打开；关闭原因与说明随重新打开一起作废，免得用户端展示与解决率统计认错
		cols := map[string]any{
			"status":        StatusOpen,
			"resolved_at":   nil,
			"closed_at":     nil,
			"closed_reason": nil,
			"closed_note":   nil,
		}
		if t.FirstRespondedAt == nil {
			cols["first_responded_at"] = s.now()
		}
		updated, err := s.repo.UpdateTicket(ctx, t.ID, t.Status, cols)
		if err != nil {
			return err
		}
		if !updated {
			return ErrStatusConflict
		}
		s.ticketChanged(ctx, realtime.OpUpdate, t.ID, t.UserID)
		s.ticketReplied(ctx, t.ID, t.UserID)
		auditData := map[string]any{
			"from":       t.Status,
			"to":         StatusOpen,
			"message_id": msg.ID.String(),
		}
		if len(attIDs) > 0 {
			auditData["images"] = len(attIDs)
		}
		if in.Source != "" {
			auditData["via"] = in.Source
		}
		if err := s.writeAudit(ctx, ActionReply, ResourceTicket, t.ID, auditData); err != nil {
			return err
		}
		// 与回复同一事务：回复回滚则通知一起消失；去重键带消息 id，每条回复恰好一条
		if s.notifier != nil {
			if err := s.notifier.TicketReplied(ctx, ReplyNotice{
				UserID:    t.UserID,
				TicketID:  t.ID,
				MessageID: msg.ID,
				TicketNo:  t.TicketNo,
				Subject:   t.Subject,
			}); err != nil {
				return err
			}
		}
		return s.completeIdem(ctx, in.Reply)
	})
}

// SetStatus 客服改状态（resolved 已解决、open 重新打开、escalated 升级动作：状态落在 open），并记一条系统消息。
func (s *Service) SetStatus(ctx context.Context, in StatusInput) error {
	if _, err := adminUser(ctx); err != nil {
		return err
	}
	to := strings.TrimSpace(in.Status)
	if !agentSettable[to] {
		return errs.Invalid(map[string]string{"status": "不支持直接设置该状态"})
	}
	reason, err := normalizeReason("reason", in.Reason)
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		t, ok, err := s.repo.LockTicket(ctx, in.TicketID, nil)
		if err != nil {
			return err
		}
		if !ok {
			return ErrTicketNotFound
		}
		if !CanTransition(t.Status, agentTargetStatus(to)) {
			return ErrStatusConflict
		}
		cols := agentStatusCols(t.Status, to, t.ResolvedAt, t.ClosedAt, t.EscalatedAt, t.ClosedReason, t.ClosedNote,
			t.Priority, s.now())
		updated, err := s.repo.UpdateTicket(ctx, t.ID, t.Status, cols)
		if err != nil {
			return err
		}
		if !updated {
			return ErrStatusConflict
		}
		s.ticketChanged(ctx, realtime.OpUpdate, t.ID, t.UserID)
		note := "客服将工单标为" + agentActionText[to]
		if reason != "" {
			note += "：" + reason
		}
		sysMsg := &model.Message{
			TicketID:   t.ID,
			AuthorKind: AuthorSystem,
			Body:       note,
		}
		if err := s.repo.InsertMessages(ctx, []*model.Message{sysMsg}); err != nil {
			return err
		}
		s.messagesAdded(ctx, t.UserID, []*model.Message{sysMsg})
		if err := s.writeAudit(ctx, ActionStatusChange, ResourceTicket, t.ID, map[string]any{
			"from":       t.Status,
			"to":         to,
			"has_reason": reason != "",
		}); err != nil {
			return err
		}
		return s.completeIdem(ctx, in.Reply)
	})
}

// agentActionText 是改状态系统消息里的动作文字（前端 systemText 认「客服将工单标为…」）。
var agentActionText = map[string]string{
	StatusResolved:       "已解决",
	StatusOpen:           "未解决",
	StatusActionEscalate: "已升级",
}
