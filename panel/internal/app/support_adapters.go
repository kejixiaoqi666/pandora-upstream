package app

import (
	"context"

	"github.com/google/uuid"

	notifysvc "github.com/aegispanel/aegis/internal/module/notify/service"
	supportsvc "github.com/aegispanel/aegis/internal/module/support/service"
)

// supportReplyNotifier 让 support 经 notify 给提单人写「工单有新回复」；去重键按回复 id，同一条回复只通知一次。
type supportReplyNotifier struct{ n *notifysvc.Service }

var _ supportsvc.ReplyNotifier = supportReplyNotifier{}

// TicketReplied 在调用方事务里写通知（站内信点开去这张工单）。
func (a supportReplyNotifier) TicketReplied(ctx context.Context, n supportsvc.ReplyNotice) error {
	return a.n.NotifyTicketReplied(ctx, n.UserID, n.TicketID, n.MessageID, n.Subject)
}

// UnseenReplies 提单人看工单前，取指向这张工单的未读「工单有新回复」站内信。
func (a supportReplyNotifier) UnseenReplies(ctx context.Context, userID, ticketID uuid.UUID) ([]uuid.UUID, error) {
	return a.n.UnreadTicketReplies(ctx, userID, ticketID)
}

// RepliesSeen 提单人看过工单后，把看之前取到的那几条标已读。
func (a supportReplyNotifier) RepliesSeen(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) error {
	return a.n.MarkTicketRepliesRead(ctx, userID, ids)
}
