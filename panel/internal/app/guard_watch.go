package app

import (
	"context"
	"time"

	"github.com/google/uuid"

	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// guardWatch 把订阅事实交给观察组（security 的 WatchSource）：时间窗内拉过订阅的订阅、按订阅号与 id 查。
type guardWatch struct{ s *subsvc.Service }

func watchCandidates(rows []subsvc.WatchSubView) []securitysvc.WatchCandidate {
	out := make([]securitysvc.WatchCandidate, 0, len(rows))
	for _, r := range rows {
		out = append(out, securitysvc.WatchCandidate{
			SubscriptionID: r.SubscriptionID, UserID: r.UserID, UID: r.UID, Reseller: r.Reseller,
			Pulls: r.Pulls, IPs: r.IPs, FirstAt: r.FirstAt, LastAt: r.LastAt,
		})
	}
	return out
}

// PulledSubscriptions 取 [from, to) 内成功拉过订阅的订阅。
func (a guardWatch) PulledSubscriptions(ctx context.Context, from, to time.Time, limit int) ([]securitysvc.WatchCandidate, error) {
	rows, err := a.s.PulledSubscriptions(ctx, from, to, limit)
	return watchCandidates(rows), err
}

// SubscriptionsByUID 按订阅号取订阅事实。
func (a guardWatch) SubscriptionsByUID(ctx context.Context, uids []int64) ([]securitysvc.WatchCandidate, error) {
	rows, err := a.s.SubscriptionsByUID(ctx, uids)
	return watchCandidates(rows), err
}

// SubscriptionsByID 按 id 取订阅事实。
func (a guardWatch) SubscriptionsByID(ctx context.Context, ids []uuid.UUID) ([]securitysvc.WatchCandidate, error) {
	rows, err := a.s.SubscriptionsByID(ctx, ids)
	return watchCandidates(rows), err
}
