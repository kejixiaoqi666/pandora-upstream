package service

// node 要的 usage 面与注入方法：流量与在线的表（留档、小时汇总、在线来源、每日历史）属 usage，node 编排入账、读计数。
//
// 装配：app 里 `nodeSvc.UseUsage(usageSvc)`，存进 Service 的 usage 字段。

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
)

// Usage 是 node 用到的 usage service 方法，由 *usagesvc.Service 实现。
type Usage interface {
	// RecordTraffic 在调用方事务里留档、扣量、写小时汇总（IngestTraffic 用）
	RecordTraffic(ctx context.Context, serverID uuid.UUID, p usagesvc.PreparedTraffic, rates map[uuid.UUID]decimal.Decimal,
		factors usagesvc.ChainFactors, m usagesvc.Membership, now time.Time) (usagesvc.TrafficResult, error)
	// RecordOnline 记一批已过滤的在线来源（IngestOnline 用）
	RecordOnline(ctx context.Context, entries []usagesvc.OnlineEntry, now time.Time) error
	// NodeLiveStats 是节点列表的在线与流量读数
	NodeLiveStats(ctx context.Context, nodeIDs []uuid.UUID, onlineSince, trafficSince time.Time) (map[uuid.UUID]usagesvc.NodeLive, error)
	// OnlineDevices、DeviceCountsAbove、DeviceCounts 是设备限制要的在线计数（窗口由 node 的设备策略给）
	OnlineDevices(ctx context.Context, since time.Time, limit int) ([]usagesvc.DeviceOnline, error)
	DeviceCountsAbove(ctx context.Context, since time.Time, minCount int) (map[uuid.UUID]int, error)
	DeviceCounts(ctx context.Context, subIDs []uuid.UUID, since time.Time) (map[uuid.UUID]int, error)
	// OnlineSubscriptions 是看板的在线订阅数
	OnlineSubscriptions(ctx context.Context, since time.Time) (int64, error)
	// TrafficByNode 是看板按节点的流量（node 补节点名）
	TrafficByNode(ctx context.Context, from, to time.Time) ([]usagesvc.NodeTraffic, error)
	// NodeTrafficSince 是数据巡检「在役节点长时间零流量」按候选节点读的流量（只读小时汇总）
	NodeTrafficSince(ctx context.Context, nodeIDs []uuid.UUID, since time.Time) (map[uuid.UUID]int64, error)
	// PurgeRetention、CompactTraffic 是定时任务 retention:node、node:compact 里 usage 的那几张表
	PurgeRetention(ctx context.Context, table string, now time.Time, batch int) (int64, error)
	CompactTraffic(ctx context.Context, now time.Time) (trimmed, merged int64, err error)
}

var _ Usage = (*usagesvc.Service)(nil)

// UseUsage 只在启动装配时调用（不并发安全）。没装配时流量与在线上报返回错误（会话层不回 ack，节点稍后重发）。
func (s *Service) UseUsage(u Usage) { s.usage = u }
