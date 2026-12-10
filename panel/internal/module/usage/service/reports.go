package service

// 看板与营收报表的流量聚合（只读小时汇总与上报留档）。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// NodeTraffic 是一个节点在窗口内的流量（实际字节，含名单外；节点名属 node，由调用方补）。
type NodeTraffic struct {
	NodeID      uuid.UUID
	Upload      int64
	Download    int64
	ActiveHours int64     // 有流量的小时桶数
	Cells       int64     // 有流量的（订阅, 小时）格子数，来自 node_user_traffic_hourly
	LastAt      time.Time // 有流量的小时桶里最新的 updated_at（最近一次入账）
}

// TrafficByNode 汇总小时桶起点落在 [from, to) 的节点流量；只返回上下行合计 > 0 的节点，顺序不保证。
func (s *Service) TrafficByNode(ctx context.Context, from, to time.Time) ([]NodeTraffic, error) {
	rows, err := s.repo.TrafficByNode(ctx, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]NodeTraffic, len(rows))
	for i, r := range rows {
		out[i] = NodeTraffic{
			NodeID: r.NodeID, Upload: r.Upload, Download: r.Download, ActiveHours: r.ActiveHours,
			Cells: r.Cells, LastAt: r.LastAt,
		}
	}
	return out, nil
}

// SubscriptionTraffic 是一份订阅在窗口内入账的流量（实际字节）。
type SubscriptionTraffic struct {
	SubscriptionID uuid.UUID
	Upload         int64
	Download       int64
	Cells          int64     // 有流量的（节点, 小时）格子数
	LastAt         time.Time // 有流量的格子里最新的 updated_at
}

// SubscriptionTrafficCovering 给要拿流量做决定的调用方（订阅不活跃暂停）：各订阅在 [from, to) 的上下行合计，
// 以及这段数据是否完整。from 先退到北京日零点：超过「按小时」天数的小时行并进了零点那一行，按原 from 截会漏掉边界那天，宁多算。
// covered=false 表示表里最早一行晚于退后的 from（保留期短于窗口、刚把保留期调长而历史已删、或刚装还没攒够），
// 缺的那段不能当成 0。
func (s *Service) SubscriptionTrafficCovering(ctx context.Context, from, to time.Time) (map[uuid.UUID]int64, bool, error) {
	day := usageDay(from)
	from = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, usageLoc).UTC()
	oldest, ok, err := s.repo.OldestUserTrafficHour(ctx)
	if err != nil || !ok || oldest.After(from) {
		return nil, false, err
	}
	rows, err := s.repo.TrafficBySubscription(ctx, from, to)
	if err != nil {
		return nil, false, err
	}
	out := make(map[uuid.UUID]int64, len(rows))
	for _, r := range rows {
		out[r.SubscriptionID] = r.Upload + r.Download
	}
	return out, true, nil
}

// TrafficBySubscription 汇总小时桶起点落在 [from, to) 的订阅流量；只返回合计 > 0 的订阅，顺序不保证。
func (s *Service) TrafficBySubscription(ctx context.Context, from, to time.Time) ([]SubscriptionTraffic, error) {
	rows, err := s.repo.TrafficBySubscription(ctx, from, to)
	if err != nil {
		return nil, err
	}
	out := make([]SubscriptionTraffic, len(rows))
	for i, r := range rows {
		out[i] = SubscriptionTraffic{
			SubscriptionID: r.SubscriptionID,
			Upload:         r.Upload, Download: r.Download,
			Cells: r.Cells, LastAt: r.LastAt,
		}
	}
	return out, nil
}

// TrafficQuality 是窗口内上报的质量计数（按服务器上报留档）。
type TrafficQuality struct {
	InvalidReports int64 // 含不合规条目的上报份数
	InvalidEntries int64 // 不合规条目合计
}

// TrafficQuality 统计 received_at 落在 [from, to) 的上报留档。
func (s *Service) TrafficQuality(ctx context.Context, from, to time.Time) (TrafficQuality, error) {
	row, err := s.repo.TrafficQuality(ctx, from, to)
	if err != nil {
		return TrafficQuality{}, err
	}
	return TrafficQuality{InvalidReports: row.InvalidReports, InvalidEntries: row.InvalidEntries}, nil
}

// NodeTrafficSince 按节点取小时桶起点不早于 since 的上下行合计（实际字节，含名单外；一条 SQL，只读小时汇总）；
// 没有流量记录的节点不在结果里（调用方按 0 处理）。
func (s *Service) NodeTrafficSince(ctx context.Context, nodeIDs []uuid.UUID, since time.Time) (map[uuid.UUID]int64, error) {
	out := make(map[uuid.UUID]int64, len(nodeIDs))
	if len(nodeIDs) == 0 {
		return out, nil
	}
	rows, err := s.repo.NodeTrafficSince(ctx, nodeIDs, since)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.NodeID] = r.Bytes
	}
	return out, nil
}
