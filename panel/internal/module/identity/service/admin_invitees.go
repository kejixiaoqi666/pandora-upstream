package service

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// InviteeItem 是用户详情「邀请与佣金」里的一位被邀请人。
type InviteeItem struct {
	ID          uuid.UUID
	Email       string
	DisplayName *string
	Status      string
	CreatedAt   time.Time
	BoundAt     time.Time
}

// UserInvitees 某人邀请的人（一页和总数），绑定时间新的在前；没邀请过或用户不存在都是空页。
func (s *Service) UserInvitees(ctx context.Context, id uuid.UUID, limit, offset int) ([]InviteeItem, int64, error) {
	rows, total, err := s.repo.InviteesOf(ctx, id, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	out := make([]InviteeItem, len(rows))
	for i, r := range rows {
		out[i] = InviteeItem{ID: r.ID, Email: r.Email, DisplayName: r.DisplayName, Status: r.Status, CreatedAt: r.CreatedAt, BoundAt: r.BoundAt}
	}
	return out, total, nil
}
