package service

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"go.uber.org/zap"

	idemsvc "github.com/aegispanel/aegis/internal/module/idempotency/service"
	settingssvc "github.com/aegispanel/aegis/internal/module/settings/service"
	"github.com/aegispanel/aegis/internal/module/support/model"
	"github.com/aegispanel/aegis/internal/module/support/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
	"github.com/aegispanel/aegis/internal/pkg/reqmeta"
	"github.com/aegispanel/aegis/internal/pkg/webhookevents"
)

// Create 用户端建单。
func (s *Service) Create(ctx context.Context, in CreateInput) (Ticket, error) {
	uid, err := customerUser(ctx)
	if err != nil {
		return Ticket{}, err
	}
	if err := normalizeCreate(&in); err != nil {
		return Ticket{}, err
	}
	attIDs, err := normalizeAttachmentIDs(in.AttachmentIDs)
	if err != nil {
		return Ticket{}, err
	}

	var relatedOrderID *uuid.UUID
	var relatedOrderNo *string
	if in.OrderID != nil {
		if s.orders == nil {
			return Ticket{}, errs.Invalid(map[string]string{"order_id": "订单不存在"})
		}
		no, err := s.orders.OwnedOrderNo(ctx, *in.OrderID)
		if e := errs.As(err); e != nil && e.Code == errs.NotFound {
			return Ticket{}, errs.Invalid(map[string]string{"order_id": "订单不存在"})
		}
		if err != nil {
			return Ticket{}, err
		}
		relatedOrderID = in.OrderID
		relatedOrderNo = &no
	}

	now := s.now()
	priority := priorityFor(in.Category)
	first, res := slaDue(priority, now)
	no, err := newTicketNo(now)
	if err != nil {
		return Ticket{}, errs.Wrap(errs.Internal, err)
	}

	var view Ticket
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		if err := s.repo.LockUserTickets(ctx, uid); err != nil {
			return err
		}
		// 在锁之后读工单规则，管理员刚改的上限对下一张建单立刻生效。
		rules, err := s.rules(ctx)
		if err != nil {
			return err
		}
		limit := rules.MaxOpenTickets
		if limit < 1 {
			limit = settingssvc.DefaultSupportMaxOpenTickets
		}
		open, err := s.repo.CountOpenTickets(ctx, uid)
		if err != nil {
			return err
		}
		if open >= int64(limit) {
			return errTooManyOpen(open)
		}

		t := &model.Ticket{
			TicketNo:            no,
			UserID:              uid,
			Subject:             in.Subject,
			Category:            in.Category,
			Priority:            priority,
			Status:              StatusOpen,
			RelatedOrderID:      relatedOrderID,
			RelatedOrderNo:      relatedOrderNo,
			SLAFirstResponseDue: first,
			SLAResolutionDue:    res,
		}
		if err := s.repo.InsertTicket(ctx, t); err != nil {
			return err
		}
		msgs := []*model.Message{{
			TicketID:   t.ID,
			AuthorID:   &uid,
			AuthorKind: AuthorUser,
			Body:       in.Body,
		}}
		if rules.AutoReply != "" {
			msgs = append(msgs, &model.Message{TicketID: t.ID, AuthorKind: AuthorSystem, Body: AutoReplyPrefix + rules.AutoReply})
		}
		if err := s.repo.InsertMessages(ctx, msgs); err != nil {
			return err
		}
		if err := s.attach(ctx, attIDs, repo.Uploader{ID: uid}, t.ID, msgs[0].ID, true); err != nil {
			return err
		}
		s.ticketChanged(ctx, realtime.OpInsert, t.ID, uid)
		s.messagesAdded(ctx, uid, msgs)
		if err := s.writeAudit(ctx, ActionCreate, ResourceTicket, t.ID, map[string]any{
			"ticket_no": t.TicketNo,
			"category":  t.Category,
			"priority":  t.Priority,
			"has_order": relatedOrderID != nil,
			"images":    len(attIDs),
		}); err != nil {
			return err
		}
		if err := webhookevents.Emit(ctx, s.events, "ticket.created", "ticket.created:"+t.ID.String(), map[string]any{"event": "ticket.created", "ticket_id": t.ID.String(), "ticket_no": t.TicketNo, "user_id": uid.String(), "category": t.Category, "priority": t.Priority, "subject": t.Subject}); err != nil {
			return err
		}

		if s.adminNotifier != nil {
			if err := s.adminNotifier.TicketActivity(ctx, AdminTicketNotice{
				Kind:      AdminNoticeOpened,
				UserID:    uid,
				TicketID:  t.ID,
				MessageID: msgs[0].ID,
				TicketNo:  t.TicketNo,
				Subject:   t.Subject,
				Body:      withImageNote(in.Body, len(attIDs)),
				SourceIP:  reqmeta.From(ctx).IP,
			}); err != nil {
				return err
			}
		}

		view = ticketFrom(*t, now)
		view.MessageCount = len(msgs)
		view.LastReplyAt = view.CreatedAt
		view.RelatedOrder = nil

		if in.Reply != nil {
			return s.completeIdem(ctx, func() (idemsvc.Response, error) {
				return in.Reply(view)
			})
		}
		return nil
	})
	if err != nil {
		return Ticket{}, err
	}
	return view, nil
}

// MyTickets 用户端「我的工单」列表。
func (s *Service) MyTickets(ctx context.Context) ([]Ticket, error) {
	uid, err := customerUser(ctx)
	if err != nil {
		return nil, err
	}
	now := s.now()
	rows, err := s.repo.UserTickets(ctx, uid, UserListLimit)
	if err != nil {
		return nil, err
	}
	out := make([]Ticket, 0, len(rows))
	for _, r := range rows {
		out = append(out, ticketFromRow(r, now))
	}
	return out, nil
}

// MyTicket 用户端工单详情。
func (s *Service) MyTicket(ctx context.Context, id uuid.UUID) (TicketDetail, error) {
	uid, err := customerUser(ctx)
	if err != nil {
		return TicketDetail{}, err
	}
	now := s.now()
	t, ok, err := s.repo.GetTicket(ctx, id, &uid)
	if err != nil {
		return TicketDetail{}, err
	}
	if !ok {
		return TicketDetail{}, ErrTicketNotFound
	}
	// 先记下此刻未读的「工单有新回复」，再读回复：这些站内信对应的回复都已提交，下面一定读得到；
	// 读完之后才到的回复这次没给用户看，它的站内信不在快照里，最后不会被标掉。取不到只记日志，这次不标
	seen := s.unseenReplies(ctx, uid, id)
	ms, err := s.repo.Messages(ctx, id)
	if err != nil {
		return TicketDetail{}, err
	}
	contacts, err := s.users.Contacts(ctx, authorIDs(ms))
	if err != nil {
		return TicketDetail{}, err
	}
	view := ticketFrom(t, now)
	view.RelatedOrder = orderRefOf(t)
	atts, err := s.attachmentsByMessage(ctx, id)
	if err != nil {
		return TicketDetail{}, err
	}
	detail := withMessages(view, withAttachments(messagesFrom(ms, contacts, true), atts))

	rules, err := s.rules(ctx)
	if err != nil {
		return TicketDetail{}, err
	}
	if rules.WaitForReply {
		for i := len(ms) - 1; i >= 0; i-- {
			// 自动回复请用户补充信息，回过之后放行一条（同 repo.LastReplyKind 的口径）
			if ms[i].AuthorKind != AuthorSystem || strings.HasPrefix(ms[i].Body, AutoReplyPrefix) {
				if ms[i].AuthorKind == AuthorUser {
					detail.ReplyBlocked = true
				}
				break
			}
		}
	}

	// 看过了就把读回复前记下的那几条站内信标已读（消息页、侧栏未读数随之减少）；
	// 标不上只记日志，不挡用户看工单，消息页里还能手动点开或全部已读
	if len(seen) > 0 {
		if err := s.notifier.RepliesSeen(ctx, uid, seen); err != nil {
			plog.From(ctx).Warn("support: 工单回复站内信标已读失败", zap.String("ticket_id", id.String()), zap.Error(err))
		}
	}
	return detail, nil
}

// unseenReplies 取本人指向这张工单的未读「工单有新回复」站内信 id；没接 notify 或取不到时返回空（只记日志）。
func (s *Service) unseenReplies(ctx context.Context, uid, ticketID uuid.UUID) []uuid.UUID {
	if s.notifier == nil {
		return nil
	}
	ids, err := s.notifier.UnseenReplies(ctx, uid, ticketID)
	if err != nil {
		plog.From(ctx).Warn("support: 读工单回复站内信失败", zap.String("ticket_id", ticketID.String()), zap.Error(err))
		return nil
	}
	return ids
}

// UserReply 用户端追加回复。attachmentIDs 是传在这张工单上、还没发出的图片；带图时正文可以为空。
func (s *Service) UserReply(ctx context.Context, id uuid.UUID, body string, attachmentIDs []uuid.UUID, reply ReplyFunc) error {
	attIDs, err := normalizeAttachmentIDs(attachmentIDs)
	if err != nil {
		return err
	}
	body, err = normalizeReplyBody(body, len(attIDs) > 0)
	if err != nil {
		return err
	}
	uid, err := customerUser(ctx)
	if err != nil {
		return err
	}
	rules, err := s.rules(ctx)
	if err != nil {
		return err
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		t, ok, err := s.repo.LockTicket(ctx, id, &uid)
		if err != nil {
			return err
		}
		if !ok {
			return ErrTicketNotFound
		}
		// 已解决的单用户再回复就重新打开成未解决（用户 2026-11-20 定），不再有「已关闭不能回复」
		if rules.WaitForReply {
			kind, ok, err := s.repo.LastReplyKind(ctx, t.ID, AutoReplyPrefix)
			if err != nil {
				return err
			}
			if ok && kind == AuthorUser {
				return ErrWaitForAgent
			}
		}
		if !CanTransition(t.Status, StatusOpen) {
			return ErrStatusConflict
		}
		msg := &model.Message{
			TicketID:   t.ID,
			AuthorID:   &uid,
			AuthorKind: AuthorUser,
			Body:       body,
		}
		if err := s.repo.InsertMessages(ctx, []*model.Message{msg}); err != nil {
			return err
		}
		if err := s.attach(ctx, attIDs, repo.Uploader{ID: uid}, t.ID, msg.ID, false); err != nil {
			return err
		}
		// 已解决的单重新打开：解决时间、关闭原因与说明一并清空
		cols := map[string]any{
			"status":        StatusOpen,
			"resolved_at":   nil,
			"closed_at":     nil,
			"closed_reason": nil,
			"closed_note":   nil,
		}
		updated, err := s.repo.UpdateTicket(ctx, t.ID, t.Status, cols)
		if err != nil {
			return err
		}
		if !updated {
			return ErrStatusConflict
		}
		s.ticketChanged(ctx, realtime.OpUpdate, t.ID, t.UserID)
		s.messagesAdded(ctx, t.UserID, []*model.Message{msg})
		s.ticketReplied(ctx, t.ID, t.UserID)
		if err := s.writeAudit(ctx, ActionReply, ResourceTicket, t.ID, map[string]any{
			"from":       t.Status,
			"to":         StatusOpen,
			"message_id": msg.ID.String(),
			"images":     len(attIDs),
		}); err != nil {
			return err
		}
		if s.adminNotifier != nil {
			if err := s.adminNotifier.TicketActivity(ctx, AdminTicketNotice{
				Kind:      AdminNoticeUserReplied,
				UserID:    uid,
				TicketID:  t.ID,
				MessageID: msg.ID,
				TicketNo:  t.TicketNo,
				Subject:   t.Subject,
				Body:      withImageNote(body, len(attIDs)),
				SourceIP:  reqmeta.From(ctx).IP,
			}); err != nil {
				return err
			}
		}
		return s.completeIdem(ctx, reply)
	})
}

// UserClose 用户端关闭工单。
func (s *Service) UserClose(ctx context.Context, id uuid.UUID, reply ReplyFunc) error {
	uid, err := customerUser(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	return s.tx.Do(ctx, func(ctx context.Context) error {
		t, ok, err := s.repo.LockTicket(ctx, id, &uid)
		if err != nil {
			return err
		}
		if !ok || t.Status == StatusResolved {
			return ErrTicketNotFound
		}
		if !CanTransition(t.Status, StatusResolved) {
			return ErrStatusConflict
		}
		cols := map[string]any{
			"status":        StatusResolved,
			"resolved_at":   now,
			"closed_at":     now,
			"closed_reason": ClosedByUser,
			"closed_note":   nil,
		}
		updated, err := s.repo.UpdateTicket(ctx, t.ID, t.Status, cols)
		if err != nil {
			return err
		}
		if !updated {
			return ErrStatusConflict
		}
		sysMsg := &model.Message{
			TicketID:   t.ID,
			AuthorKind: AuthorSystem,
			Body:       "用户已关闭此工单",
		}
		if err := s.repo.InsertMessages(ctx, []*model.Message{sysMsg}); err != nil {
			return err
		}
		s.ticketChanged(ctx, realtime.OpUpdate, t.ID, t.UserID)
		s.messagesAdded(ctx, t.UserID, []*model.Message{sysMsg})
		if err := s.writeAudit(ctx, ActionClose, ResourceTicket, t.ID, map[string]any{
			"from":          t.Status,
			"to":            StatusResolved,
			"closed_reason": ClosedByUser,
		}); err != nil {
			return err
		}
		return s.completeIdem(ctx, reply)
	})
}

// Withdraw 用户端撤回工单（无幂等）。
func (s *Service) Withdraw(ctx context.Context, id uuid.UUID, reason string) error {
	reason, err := normalizeReason("reason", reason)
	if err != nil {
		return err
	}
	uid, err := customerUser(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	return s.tx.Do(ctx, func(ctx context.Context) error {
		t, ok, err := s.repo.LockTicket(ctx, id, &uid)
		if err != nil {
			return err
		}
		if !ok {
			return ErrTicketNotFound
		}
		if t.Status == StatusResolved {
			return ErrAlreadyClosed
		}
		if t.FirstRespondedAt != nil {
			return ErrAgentReplied
		}
		if !CanTransition(t.Status, StatusResolved) {
			return ErrStatusConflict
		}
		var closedNote *string
		if reason != "" {
			closedNote = &reason
		}
		cols := map[string]any{
			"status":        StatusResolved,
			"resolved_at":   now,
			"closed_at":     now,
			"closed_reason": ClosedWithdrawn,
			"closed_note":   closedNote,
		}
		updated, err := s.repo.UpdateTicket(ctx, t.ID, t.Status, cols)
		if err != nil {
			return err
		}
		if !updated {
			return ErrStatusConflict
		}
		body := "用户已撤回此工单"
		if reason != "" {
			body += "：" + reason
		}
		sysMsg := &model.Message{
			TicketID:   t.ID,
			AuthorKind: AuthorSystem,
			Body:       body,
		}
		if err := s.repo.InsertMessages(ctx, []*model.Message{sysMsg}); err != nil {
			return err
		}
		s.ticketChanged(ctx, realtime.OpUpdate, t.ID, t.UserID)
		s.messagesAdded(ctx, t.UserID, []*model.Message{sysMsg})
		return s.writeAudit(ctx, ActionWithdraw, ResourceTicket, t.ID, map[string]any{
			"from":          t.Status,
			"to":            StatusResolved,
			"closed_reason": ClosedWithdrawn,
			"has_note":      reason != "",
		})
	})
}
