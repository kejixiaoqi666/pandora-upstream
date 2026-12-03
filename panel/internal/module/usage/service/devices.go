package service

// 设备数限制要的在线计数（按订阅、跨节点去重）。判定策略、窗口、strict 名单都在 node，这里只按给定窗口数。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// DeviceOnline 是一份订阅在窗口内的在线读数。
type DeviceOnline struct {
	SubscriptionID uuid.UUID
	// Online 是跨节点去重的设备数；Nodes 是有在线记录的节点数
	Online     int
	Nodes      int
	LastSeenAt time.Time
}

// OnlineDevices 返回 since 之后有在线记录的订阅，按跨节点去重设备数降序，同数按最近在线、再按 id，最多 limit 条（一条 SQL）。
func (s *Service) OnlineDevices(ctx context.Context, since time.Time, limit int) ([]DeviceOnline, error) {
	rows, err := s.repo.OnlineDeviceOverview(ctx, since, limit)
	if err != nil {
		return nil, err
	}
	out := make([]DeviceOnline, len(rows))
	for i, r := range rows {
		out[i] = DeviceOnline{SubscriptionID: r.SubscriptionID, Online: r.Online, Nodes: r.Nodes, LastSeenAt: r.LastSeenAt}
	}
	return out, nil
}

// DeviceCountsAbove 返回 since 之后跨节点去重设备数大于 minCount 的订阅 → 设备数（strict 判定用）。
func (s *Service) DeviceCountsAbove(ctx context.Context, since time.Time, minCount int) (map[uuid.UUID]int, error) {
	return s.repo.DeviceCountsAbove(ctx, since, minCount)
}

// DeviceCounts 返回给定订阅 since 之后的跨节点去重设备数；没有在线记录的订阅不在结果里。subIDs 为空不查库。
func (s *Service) DeviceCounts(ctx context.Context, subIDs []uuid.UUID, since time.Time) (map[uuid.UUID]int, error) {
	return s.repo.DeviceCounts(ctx, subIDs, since)
}
