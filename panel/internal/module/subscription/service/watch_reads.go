package service

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/subscription/repo"
)

// 观察组读订阅事实（security 模块经 app 适配器调）：只读，不解密任何拉取日志字段。

// WatchSubView 是一份订阅的事实；窗口查询额外带拉取次数、不同来源 IP 数与首末拉取时刻。
type WatchSubView = repo.WatchSubRec

// PulledSubscriptions 列出 [from, to) 内成功拉过订阅的订阅，最多 limit 份。
func (s *Service) PulledSubscriptions(ctx context.Context, from, to time.Time, limit int) ([]WatchSubView, error) {
	rows, err := s.repo.PulledSubscriptions(ctx, from, to, limit)
	return rows, subErr(err)
}

// SubscriptionsByUID 按订阅号取订阅事实。
func (s *Service) SubscriptionsByUID(ctx context.Context, uids []int64) ([]WatchSubView, error) {
	rows, err := s.repo.SubscriptionsByUID(ctx, uids)
	return rows, subErr(err)
}

// SubscriptionsByID 按 id 取订阅事实。
func (s *Service) SubscriptionsByID(ctx context.Context, ids []uuid.UUID) ([]WatchSubView, error) {
	rows, err := s.repo.SubscriptionsByID(ctx, ids)
	return rows, subErr(err)
}
