package service

// 在线上报的编排与节点列表的在线、流量读数。在线来源与每日历史的表在 usage 模块。

import (
	"context"
	"net/netip"
	"time"

	"github.com/google/uuid"

	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
)

// trafficListWindow 是节点列表里流量的时间窗。
const trafficListWindow = 24 * time.Hour

// IngestOnline 记一批在线来源：只收这台服务器上的节点、名单内（m）的正 uid；其余丢弃。留下的交给 usage（换订阅、
// 只存设备键的 HMAC 摘要、写在线来源与每日历史），再把通过认证的来源记进防御层的认证来源回放。
// 不开事务：在线是遥测，每条语句各自提交，下一分钟就补上。
func (s *Service) IngestOnline(ctx context.Context, serverID uuid.UUID, entries []OnlineEntry, m RosterMembership) error {
	if len(entries) == 0 {
		return nil
	}
	if s.usage == nil {
		return errUsageMissing
	}
	var nodeIDs []uuid.UUID
	seenNode := map[uuid.UUID]bool{}
	for _, e := range entries {
		if !seenNode[e.NodeID] {
			seenNode[e.NodeID] = true
			nodeIDs = append(nodeIDs, e.NodeID)
		}
	}
	onServer, err := s.repo.ServerNodeIDs(ctx, serverID, nodeIDs)
	if err != nil {
		return err
	}
	kept := make([]OnlineEntry, 0, len(entries))
	for _, e := range entries {
		if !onServer[e.NodeID] || e.UID <= 0 || !m.Has(e.NodeID, e.UID) {
			continue
		}
		kept = append(kept, e)
	}
	if len(kept) == 0 {
		return nil
	}
	in := make([]usagesvc.OnlineEntry, len(kept))
	for i, e := range kept {
		in[i] = usagesvc.OnlineEntry(e)
	}
	if err := s.usage.RecordOnline(ctx, in, s.now()); err != nil {
		return err
	}
	// 认证成功过的机房 / 扫描器来源交 security 记（防御的回放与豁免用），按条目顺序摊平。
	var ips []netip.Addr
	for _, e := range kept {
		ips = append(ips, e.IPs...)
	}
	s.defense.RecordAuthSources(ctx, ips)
	return nil
}

// NodeLiveStat 是节点列表一行的在线与流量读数。
type NodeLiveStat struct {
	// OnlineUsers 是设备识别窗口（设置 devices.window_minutes）内在线的订阅数
	OnlineUsers int
	// OnlineIPs 是窗口内在线的 (订阅, 设备键) 数
	OnlineIPs int
	// TrafficBytes24h 是近 24 小时的实际字节（未乘倍率、含名单外，按整点桶）
	TrafficBytes24h int64
}

// NodeLiveStats 按节点 id 批量取在线与 24 小时流量（usage 一条 SQL）；没有数据的节点不在结果里（调用方按零值处理）。
func (s *Service) NodeLiveStats(ctx context.Context, nodeIDs []uuid.UUID) (map[uuid.UUID]NodeLiveStat, error) {
	out := make(map[uuid.UUID]NodeLiveStat, len(nodeIDs))
	if len(nodeIDs) == 0 {
		return out, nil
	}
	if s.usage == nil {
		return nil, errUsageMissing
	}
	now := s.now()
	live, err := s.usage.NodeLiveStats(ctx, nodeIDs, now.Add(-s.onlineWindow(ctx)), now.Add(-trafficListWindow))
	if err != nil {
		return nil, err
	}
	for id, r := range live {
		out[id] = NodeLiveStat{OnlineUsers: r.OnlineUsers, OnlineIPs: r.OnlineIPs, TrafficBytes24h: r.TrafficBytes}
	}
	return out, nil
}
