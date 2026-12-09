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

// OnlineDevices 返回 since 之后有在线记录的订阅（排除自家出口与共用中转 IP），按跨节点去重设备数降序，同数按最近在线、再按 id，最多 limit 条（一条 SQL）。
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

// CleanOnlineExitCounts 返回 since 之后排除自家出口与共用中转后的全部订阅在线计数（无截断，供合用断连评估使用）。
func (s *Service) CleanOnlineExitCounts(ctx context.Context, since time.Time) ([]DeviceOnline, error) {
	rows, err := s.repo.CleanOnlineExitCounts(ctx, since)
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
// 若装配了短时断连租约端口，活跃租约里 floor > minCount 的订阅会按 max(实时计数, floor) 合并，确保租约期内不提前放回。
func (s *Service) DeviceCountsAbove(ctx context.Context, since time.Time, minCount int) (map[uuid.UUID]int, error) {
	out, err := s.repo.DeviceCountsAbove(ctx, since, minCount)
	if err != nil {
		return nil, err
	}
	if s.disconnectFloor == nil {
		return out, nil
	}
	floors, err := s.disconnectFloor.ActiveDisconnectFloors(ctx, s.now())
	if err != nil {
		return nil, err
	}
	return mergeDisconnectFloors(out, floors, minCount), nil
}

func mergeDisconnectFloors(out, floors map[uuid.UUID]int, minCount int) map[uuid.UUID]int {
	if out == nil {
		out = make(map[uuid.UUID]int)
	}
	for subID, floor := range floors {
		if floor > minCount {
			out[subID] = max(out[subID], floor)
		}
	}
	return out
}

// DeviceCounts 返回给定订阅 since 之后的跨节点去重设备数（排除自家出口与共用中转 IP）；没有在线记录的订阅不在结果里。subIDs 为空不查库。
func (s *Service) DeviceCounts(ctx context.Context, subIDs []uuid.UUID, since time.Time) (map[uuid.UUID]int, error) {
	return s.repo.DeviceCounts(ctx, subIDs, since)
}

// KindBreakdown 是订阅集合在回看窗口内各来源性质的不同设备键摘要数。
type KindBreakdown struct {
	ResMob     int
	Datacenter int
	Own        int
	Relay      int
	Unknown    int
}

// UsageKindBreakdown 汇总订阅集合近 days 天各来源性质的不同设备键摘要数。subIDs 为空不查库。
func (s *Service) UsageKindBreakdown(ctx context.Context, subIDs []uuid.UUID, days int) (KindBreakdown, error) {
	var out KindBreakdown
	if len(subIDs) == 0 {
		return out, nil
	}
	days = clampDays(days)
	since := usageDay(s.now().AddDate(0, 0, -(days - 1)))
	sinceDay := time.Date(since.Year(), since.Month(), since.Day(), 0, 0, 0, 0, usageLoc)
	rows, err := s.repo.UsageKindBreakdown(ctx, subIDs, sinceDay)
	if err != nil {
		return out, err
	}
	for _, r := range rows {
		switch r.SourceKind {
		case SourceKindResMob:
			out.ResMob += r.Hashes
		case SourceKindDatacenter:
			out.Datacenter += r.Hashes
		case SourceKindOwn:
			out.Own += r.Hashes
		case SourceKindRelay:
			out.Relay += r.Hashes
		default:
			out.Unknown += r.Hashes
		}
	}
	return out, nil
}
