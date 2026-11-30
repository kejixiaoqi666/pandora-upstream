package service

// 在线来源入账、节点列表的在线与流量读数、看板的在线订阅数。

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/netip"
	"sort"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/usage/repo"
	"github.com/aegispanel/aegis/internal/pkg/crypto"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// aliveRefresh 是在线记录 last_seen_at 的刷新粒度，必须远小于最短的设备识别窗口（5 分钟，settings 的 devices.window_minutes
// 最小档；「在线」的窗口由 node 的设备策略给）：时间戳最多落后 2 分钟加一个上报间隔，仍在窗口内。
const aliveRefresh = 2 * time.Minute

// errKeysMissing 是没给在线设备键的 HMAC 密钥。
var errKeysMissing = errors.New("usage: 在线设备键的 HMAC 密钥未装配")

// OnlineEntry 是一个节点上一个用户当前在线的来源 IP。
type OnlineEntry struct {
	NodeID uuid.UUID
	UID    int64
	IPs    []netip.Addr
}

// DeviceKey 是一个来源地址的设备键（node 的防御层按同一个键归并来源）：IPv4 按地址，IPv6 按 /64（同一台设备的隐私地址会轮换）；先 Unmap、去掉 zone。
func DeviceKey(a netip.Addr) string {
	a = a.Unmap().WithZone("")
	if a.Is4() {
		return a.String()
	}
	return netip.PrefixFrom(a, 64).Masked().String()
}

// RecordOnline 记一批在线来源。调用方（node）已只留这台服务器上的节点、名单内的正 uid；这里把 uid 换成订阅（找不到的丢弃）、
// 只存设备键的 HMAC 摘要，再记进当天的在线历史。不开事务：在线是遥测，每条语句各自提交，下一分钟就补上。now 是收到的时刻。
func (s *Service) RecordOnline(ctx context.Context, entries []OnlineEntry, now time.Time) error {
	if len(entries) == 0 {
		return nil
	}
	var uids []int64
	seenUID := map[int64]bool{}
	for _, e := range entries {
		if !seenUID[e.UID] {
			seenUID[e.UID] = true
			uids = append(uids, e.UID)
		}
	}
	subs, err := s.charger.SubscriptionIDsByNodeUIDs(ctx, uids)
	if err != nil {
		return err
	}
	if s.keys == nil {
		return errKeysMissing
	}
	rows := aliveRows(entries, subs, func(b []byte) []byte { return s.keys.HMAC(crypto.InfoHMACNodeDevice, b) })
	seenAt := now.UTC().Truncate(time.Microsecond)
	if err := s.repo.UpsertAliveIPs(ctx, seenAt, aliveRefresh, rows); err != nil {
		return err
	}
	// 每日历史是遥测里的遥测：记不上不挡在线上报，下一分钟补
	if err := s.repo.UpsertUsageDaily(ctx, usageDay(seenAt), seenAt, aliveRefresh, rows); err != nil {
		plog.From(ctx).Warn("记录在线设备每日历史失败", zap.Error(err))
	}
	return nil
}

// aliveRows 把条目摊平成 (节点, 订阅, 设备键哈希)，去重并按 (节点, 订阅, 哈希) 排序：
// 一条 INSERT … ON CONFLICT DO UPDATE 不能两次碰同一行，同一设备也可能报两遍。找不到订阅的 uid、无效地址跳过。
func aliveRows(entries []OnlineEntry, subs map[int64]uuid.UUID, mac func([]byte) []byte) []repo.AliveRow {
	seen := map[repo.AliveRow]bool{}
	var out []repo.AliveRow
	for _, e := range entries {
		subID, ok := subs[e.UID]
		if !ok {
			continue
		}
		for _, ip := range e.IPs {
			if !ip.IsValid() {
				continue
			}
			r := repo.AliveRow{NodeID: e.NodeID, SubscriptionID: subID, IPHash: hex.EncodeToString(mac([]byte(DeviceKey(ip))))}
			if !seen[r] {
				seen[r] = true
				out = append(out, r)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if c := bytes.Compare(out[i].NodeID[:], out[j].NodeID[:]); c != 0 {
			return c < 0
		}
		if c := bytes.Compare(out[i].SubscriptionID[:], out[j].SubscriptionID[:]); c != 0 {
			return c < 0
		}
		return out[i].IPHash < out[j].IPHash
	})
	return out
}

// NodeLive 是节点列表一行的在线与流量读数。
type NodeLive struct {
	// OnlineUsers 是 onlineSince 之后在线的订阅数
	OnlineUsers int
	// OnlineIPs 是 onlineSince 之后在线的 (订阅, 设备键) 数
	OnlineIPs int
	// TrafficBytes 是小时桶起点不早于 trafficSince 的实际字节（未乘倍率、含名单外）
	TrafficBytes int64
}

// NodeLiveStats 按节点 id 批量取在线与流量（一条 SQL）；没有数据的节点不在结果里（调用方按零值处理）。
func (s *Service) NodeLiveStats(ctx context.Context, nodeIDs []uuid.UUID, onlineSince, trafficSince time.Time) (map[uuid.UUID]NodeLive, error) {
	out := make(map[uuid.UUID]NodeLive, len(nodeIDs))
	if len(nodeIDs) == 0 {
		return out, nil
	}
	rows, err := s.repo.NodeLiveStats(ctx, nodeIDs, onlineSince, trafficSince)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.NodeID] = NodeLive{OnlineUsers: r.OnlineUsers, OnlineIPs: r.OnlineIPs, TrafficBytes: r.TrafficBytes24h}
	}
	return out, nil
}

// OnlineSubscriptions 数 since 之后有在线来源的订阅（去重，一条 SQL）。
func (s *Service) OnlineSubscriptions(ctx context.Context, since time.Time) (int64, error) {
	return s.repo.OnlineSubscriptions(ctx, since)
}
