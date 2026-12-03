package service

import (
	"context"

	"github.com/aegispanel/aegis/internal/module/support/model"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	"github.com/aegispanel/aegis/internal/pkg/realtime"
)

// AutoCloseBatch 是一轮自动关闭最多处理的工单数，剩下的下一轮接着关。
const AutoCloseBatch = 200

// autoCloseNote 是自动关闭时写进对话的系统消息。
const autoCloseNote = "工单 3 天内没有新消息，已自动标为已解决；如还有问题，直接回复这个工单即可重新打开"

// AutoCloseScheduled 是定时任务入口（没有登录主体，审计记 system）：把所有「未解决」且超过 AutoCloseAfter（3 天，写死）
// 没有更新的工单标为已解决（原因：自动），返回处理的张数。用户之后再回复会重新打开。
func (s *Service) AutoCloseScheduled(ctx context.Context) (int, error) {
	if !CanTransition(StatusOpen, StatusResolved) {
		return 0, errs.Newf(errs.Internal, "工单状态机不允许 open -> resolved")
	}

	now := s.now()
	before := now.Add(-AutoCloseAfter)

	var closedCount int
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		candidates, err := s.repo.LockAutoCloseCandidates(ctx, before, AutoCloseBatch)
		if err != nil {
			return err
		}
		if len(candidates) == 0 {
			return nil
		}

		type closedItem struct {
			candidateIndex int
			msg            *model.Message
		}
		var closedItems []closedItem
		var msgs []*model.Message

		closeCols := map[string]any{
			"status":        StatusResolved,
			"resolved_at":   now,
			"closed_at":     now,
			"closed_reason": ClosedAuto,
			"closed_note":   nil,
		}

		for i, c := range candidates {
			ok, err := s.repo.UpdateTicket(ctx, c.ID, StatusOpen, closeCols)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			m := &model.Message{
				TicketID:   c.ID,
				AuthorKind: AuthorSystem,
				Body:       autoCloseNote,
			}
			msgs = append(msgs, m)
			closedItems = append(closedItems, closedItem{
				candidateIndex: i,
				msg:            m,
			})
		}

		if len(msgs) == 0 {
			return nil
		}

		if err := s.repo.InsertMessages(ctx, msgs); err != nil {
			return err
		}

		for _, item := range closedItems {
			c := candidates[item.candidateIndex]
			s.ticketChanged(ctx, realtime.OpUpdate, c.ID, c.UserID)
			s.messagesAdded(ctx, c.UserID, []*model.Message{item.msg})
			if err := s.writeAudit(ctx, ActionAutoClose, ResourceTicket, c.ID, map[string]any{
				"from":          StatusOpen,
				"to":            StatusResolved,
				"closed_reason": ClosedAuto,
				"hours":         int(AutoCloseAfter.Hours()),
			}); err != nil {
				return err
			}
		}

		closedCount = len(closedItems)
		return nil
	})
	if err != nil {
		return 0, err
	}
	return closedCount, nil
}
