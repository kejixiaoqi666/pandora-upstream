package service

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// ReportNodeCounts 是看板的节点计数。
type ReportNodeCounts struct {
	Total  int64 // 未删除、未退役且 serving_status='active' 的节点
	Online int64 // 其中所在服务器心跳在 NodeStaleAfter 之内（与节点列表的 online 筛选同口径）
	// OnlineUsers 是此刻在线的用户（订阅）数，窗口与节点列表的在线用户同一个（设备识别窗口）
	OnlineUsers int64
}

// ReportNodeCounts 数出活跃节点总数与在线数（一条 SQL），在线用户数经 usage 另数（一条 SQL）。
func (s *Service) ReportNodeCounts(ctx context.Context, now time.Time) (ReportNodeCounts, error) {
	if s.usage == nil {
		return ReportNodeCounts{}, errUsageMissing
	}
	row, err := s.repo.ReportNodeCounts(ctx, now.Add(-NodeStaleAfter))
	if err != nil {
		return ReportNodeCounts{}, err
	}
	users, err := s.usage.OnlineSubscriptions(ctx, now.Add(-s.onlineWindow(ctx)))
	if err != nil {
		return ReportNodeCounts{}, err
	}
	return ReportNodeCounts{Total: row.Total, Online: row.Online, OnlineUsers: users}, nil
}

// NodeRef 是失联节点的样例。
type NodeRef struct {
	ID   uuid.UUID
	Name string // display_name 非空用它，否则 name
}

// OfflineNodes 是失联节点统计：active 但所在服务器从没心跳或心跳超过 NodeStaleAfter（与节点列表的 offline 筛选同口径）。
type OfflineNodes struct {
	Count                 int64
	Sample                []NodeRef // 心跳最旧的至多 sample 个（从没心跳过的排最后）
	LongestOfflineSeconds *int64    // 最旧心跳距 now 的秒数；全都没心跳过或没有失联节点时为 nil
}

// OfflineNodes 一条 SQL 取失联节点的数量、样例与最长失联时长。
func (s *Service) OfflineNodes(ctx context.Context, now time.Time, sample int) (OfflineNodes, error) {
	onlineSince := now.Add(-NodeStaleAfter)
	rows, err := s.repo.OfflineNodes(ctx, now, onlineSince, sample)
	if err != nil {
		return OfflineNodes{}, err
	}
	if len(rows) == 0 {
		return OfflineNodes{Count: 0, Sample: []NodeRef{}}, nil
	}
	sampleOut := make([]NodeRef, len(rows))
	for i, r := range rows {
		sampleOut[i] = NodeRef{ID: r.ID, Name: r.Name}
	}
	return OfflineNodes{
		Count:                 rows[0].Total,
		Sample:                sampleOut,
		LongestOfflineSeconds: rows[0].Longest,
	}, nil
}

// 证书快到期的门槛：IP 证书约 6 天一换，剩 2 天还没续上就要看；域名与手填证书剩 14 天。
const (
	CertExpiringIP     = 2 * 24 * time.Hour
	CertExpiringDomain = 14 * 24 * time.Hour
)

// CertAttention 是证书要处理的节点统计。
type CertAttention struct {
	Count    int64     // 要处理的节点数（一个节点既失败又快到期只算一次）
	Failing  int64     // 其中申请或续期失败的
	Expiring int64     // 其中快到期或已过期的
	Sample   []NodeRef // 到期最早的至多 sample 个（还没有证书的排最前）
}

// CertAttentionNodes 统计证书要处理的节点：未删除、serving_status='active'、cert_state_at 非空，且
// failing（cert_error_code 非空）或 expiring（cert_not_after 早于门槛：IP 证书为 now+CertExpiringIP，
// 其余为 now+CertExpiringDomain；已过期同样算 expiring）。
func (s *Service) CertAttentionNodes(ctx context.Context, now time.Time, sample int) (CertAttention, error) {
	ipDeadline := now.Add(CertExpiringIP)
	domainDeadline := now.Add(CertExpiringDomain)
	rows, err := s.repo.CertAttentionNodes(ctx, ipDeadline, domainDeadline, sample)
	if err != nil {
		return CertAttention{}, err
	}
	if len(rows) == 0 {
		return CertAttention{Sample: []NodeRef{}}, nil
	}
	sampleOut := make([]NodeRef, len(rows))
	for i, r := range rows {
		sampleOut[i] = NodeRef{ID: r.ID, Name: r.Name}
	}
	return CertAttention{
		Count:    rows[0].Total,
		Failing:  rows[0].Failing,
		Expiring: rows[0].Expiring,
		Sample:   sampleOut,
	}, nil
}

// ConfigLaggingCount 数配置落后的节点：落在 ServedOnServerCond 上、面板算出的期望配置摘要与节点回报的已应用摘要不同（含从没应用过）。
// 期望摘要经 serverConfigsWithSkips 现算（与节点列表的生效状态同一口径）；面板生成文档失败、本次下发不含的节点算落后
// （节点端拿不到它的配置，入站已停）；其余没有期望摘要的节点不计。
func (s *Service) ConfigLaggingCount(ctx context.Context) (int64, error) {
	rows, err := s.repo.ServedNodeApplied(ctx)
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	serverSet := make(map[uuid.UUID]struct{})
	for _, row := range rows {
		serverSet[row.ServerID] = struct{}{}
	}
	serverIDs := make([]uuid.UUID, 0, len(serverSet))
	for id := range serverSet {
		serverIDs = append(serverIDs, id)
	}
	configs, skips, err := s.serverConfigsWithSkips(ctx, serverIDs)
	if err != nil {
		return 0, err
	}
	desired := make(map[uuid.UUID]string)
	for _, docs := range configs {
		for _, doc := range docs {
			desired[doc.NodeID] = doc.SHA256
		}
	}
	var lagging int64
	for _, row := range rows {
		if _, skipped := skips[row.NodeID]; skipped {
			lagging++
			continue
		}
		exp, ok := desired[row.NodeID]
		if !ok {
			continue
		}
		if row.AppliedSHA256 == nil || *row.AppliedSHA256 != exp {
			lagging++
		}
	}
	return lagging, nil
}

// NodeTraffic 是一个节点在窗口内的流量（实际字节，含名单外）。
type NodeTraffic struct {
	NodeID      uuid.UUID
	Name        string
	DisplayName *string
	Upload      int64
	Download    int64
	ActiveHours int64     // 有流量的小时桶数
	Cells       int64     // 有流量的（订阅, 小时）格子数，来自 node_user_traffic_hourly
	LastAt      time.Time // 有流量的小时桶里最新的 updated_at（最近一次入账）
}

// TrafficByNode 汇总小时桶起点落在 [from, to) 的节点流量（usage 一条 SQL），再补节点名（一条 SQL）；
// 只返回上下行合计 > 0、节点行还在的节点（含已删除的），顺序不保证。
func (s *Service) TrafficByNode(ctx context.Context, from, to time.Time) ([]NodeTraffic, error) {
	if s.usage == nil {
		return nil, errUsageMissing
	}
	rows, err := s.usage.TrafficByNode(ctx, from, to)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.NodeID
	}
	labels, err := s.NodeLabels(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]NodeTraffic, 0, len(rows))
	for _, r := range rows {
		l, ok := labels[r.NodeID]
		if !ok {
			continue
		}
		out = append(out, NodeTraffic{
			NodeID: r.NodeID, Name: l.Name, DisplayName: l.DisplayName,
			Upload: r.Upload, Download: r.Download, ActiveHours: r.ActiveHours,
			Cells: r.Cells, LastAt: r.LastAt,
		})
	}
	return out, nil
}

// NodeLabel 是节点的名称与展示名（原值，展示名可空）。
type NodeLabel struct {
	Name        string
	DisplayName *string
}

// NodeLabels 批量取节点的名称与展示名，含已删除的节点；不存在的 id 不在结果里（一条 SQL）。给只有节点 id 的用量聚合补名字。
func (s *Service) NodeLabels(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]NodeLabel, error) {
	rows, err := s.repo.NodeLabels(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]NodeLabel, len(rows))
	for _, r := range rows {
		out[r.ID] = NodeLabel{Name: r.Name, DisplayName: r.DisplayName}
	}
	return out, nil
}
