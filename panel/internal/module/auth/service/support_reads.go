package service

import (
	"context"

	"github.com/google/uuid"
)

// IsActiveAdmin 报告该用户此刻是不是可登录的管理员；notify 的 Telegram 管理员校验用。
func (s *Service) IsActiveAdmin(ctx context.Context, userID uuid.UUID) (bool, error) {
	return s.stillAdmin(ctx, userID)
}
