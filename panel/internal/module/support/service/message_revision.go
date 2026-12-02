package service

import (
	"context"

	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// EditMessage 编辑客服公开消息或内部备注；用户消息、系统消息及已撤回消息不可编辑。
func (s *Service) EditMessage(ctx context.Context, in MessageMutationInput) error {
	return s.mutateMessage(ctx, in, false)
}

// WithdrawMessage 撤回客服消息，原文保留但不再展示，也不允许恢复。
func (s *Service) WithdrawMessage(ctx context.Context, in MessageWithdrawInput) error {
	return s.mutateMessage(ctx, MessageMutationInput{
		TicketID: in.TicketID, MessageID: in.MessageID, Version: in.Version, Reply: in.Reply,
	}, true)
}

func (s *Service) mutateMessage(ctx context.Context, in MessageMutationInput, withdraw bool) error {
	actor, err := adminUser(ctx)
	if err != nil {
		return err
	}
	if in.Version < 1 {
		return errs.Invalid(map[string]string{"version": "请提供消息当前版本"})
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		// 所有消息变更与附件操作共用工单行锁，避免编辑、撤回、关单互相覆盖。
		t, ok, err := s.repo.LockTicket(ctx, in.TicketID, nil)
		if err != nil {
			return err
		}
		if !ok {
			return ErrTicketNotFound
		}
		m, rev, ok, err := s.repo.MessageRevisionByID(ctx, t.ID, in.MessageID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrMessageNotFound
		}
		if m.AuthorKind != AuthorAgent {
			return ErrMessageNotEditable
		}
		if rev.Withdrawn {
			return ErrMessageWithdrawn
		}
		if rev.Version != in.Version {
			return ErrMessageVersion
		}
		body := ""
		action := ActionMessageWithdraw
		if !withdraw {
			action = ActionMessageEdit
			atts, err := s.attachmentsByMessage(ctx, t.ID)
			if err != nil {
				return err
			}
			body, err = normalizeReplyBody(in.Body, len(atts[m.ID]) > 0)
			if err != nil {
				return err
			}
		}
		updated, err := s.repo.UpdateMessageRevision(ctx, t.ID, m.ID, actor, body, withdraw, in.Version)
		if err != nil {
			return err
		}
		if !updated {
			return ErrMessageVersion
		}
		s.rt.Changed(ctx, realtime.TopicTickets, rtTableMessages, realtime.OpUpdate, m.ID, &t.UserID)
		s.ticketReplied(ctx, t.ID, t.UserID)
		if err := s.writeAudit(ctx, action, ResourceTicket, t.ID, map[string]any{
			"message_id": m.ID.String(), "version": in.Version + 1, "withdrawn": withdraw,
		}); err != nil {
			return err
		}
		return s.completeIdem(ctx, in.Reply)
	})
}
