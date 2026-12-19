package service

// 流量上报入账（usage 的部分）：留档、经 subscription 扣量、写两张小时汇总。事务、重试、节点倍率与节点本周期用量由 node 的
// IngestTraffic 编排，这里只在它的事务里执行。

import (
	"context"
	"encoding/hex"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/aegispanel/aegis/internal/module/usage/repo"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// ErrTrafficReportConflict 是同一服务器同一 report_id 再来一份内容不同的上报。只有节点端缺陷才会出现：
// 入账方已记 ERROR 日志（带 req_id、server_id、report_id 与两份摘要），会话层照样回 TrafficAck（节点丢掉这份）、不入账，
// 否则节点重连后原样重发、死循环。
var ErrTrafficReportConflict = errors.New("usage: 同一上报编号内容不同")

// TrafficReport 是节点的一份流量上报（这台服务器各节点的增量）。
type TrafficReport struct {
	// ReportID 是节点给的幂等键：同一服务器同一 id 只入账一次，内容不同是错误（ErrTrafficReportConflict）
	ReportID string
	Entries  []TrafficEntry
}

// TrafficEntry 是一个节点上一个用户的增量字节数（实际字节，未乘倍率）。
// ChainCode 是入口链式的成员编号、ChainGroup 是它所属的组：编号非 0 时按 节点倍率 × 该成员倍率 计费（见 RecordTraffic 的 factors）。
// 编号只在组内单调、删组重建会重用，成员的稳定身份是 (组, 编号)；编号为 0 时组不算数（规整成零值）。
type TrafficEntry struct {
	NodeID           uuid.UUID
	UID              int64
	ChainGroup       uuid.UUID
	ChainCode        int
	Upload, Download uint64
}

// ChainMember 是入口链式成员的稳定身份：组 ID 加组内编号。
type ChainMember struct {
	Group uuid.UUID
	Code  int
}

// ChainFactors 是入口链式的成员倍率：入口节点 → 成员 → 倍率。成员要挂在上报的那个入口节点名下才认。
type ChainFactors map[uuid.UUID]map[ChainMember]decimal.Decimal

// Membership 回答「这台服务器最近真正收到的名单里，节点 nodeID 有没有 uid」，由 node 的会话层实现。
// 流量只扣名单内的 uid、在线来源只收名单内的 uid；名单外的条目照样留档，不扣费。
type Membership interface {
	Has(nodeID uuid.UUID, uid int64) bool
}

// PreparedTraffic 是一份已校验、按规范顺序排好、算过摘要的上报：事务外准备一次，入账重试时复用。
type PreparedTraffic struct {
	reportID    string
	entries     []TrafficEntry
	entriesJSON string
	digest      string
}

// PrepareTraffic 校验并规整一份上报：编号不合规或条目过多回 ErrTrafficReportInvalid。
func PrepareTraffic(r TrafficReport) (PreparedTraffic, error) {
	if !validReportID(r.ReportID) || len(r.Entries) > maxTrafficReportEntries {
		return PreparedTraffic{}, ErrTrafficReportInvalid
	}
	sorted, digest := canonicalTraffic(r.Entries)
	entriesJSON, err := archiveJSON(sorted)
	if err != nil {
		return PreparedTraffic{}, err
	}
	return PreparedTraffic{reportID: r.ReportID, entries: sorted, entriesJSON: entriesJSON, digest: hex.EncodeToString(digest[:])}, nil
}

// NodeIDs 是这份上报涉及的节点（去重，按规范顺序首次出现的先后）。
func (p PreparedTraffic) NodeIDs() []uuid.UUID {
	ids := make([]uuid.UUID, 0, 4)
	seen := map[uuid.UUID]bool{}
	for _, e := range p.entries {
		if !seen[e.NodeID] {
			seen[e.NodeID] = true
			ids = append(ids, e.NodeID)
		}
	}
	return ids
}

// ChainGroups 是这份上报里成员编号非 0 的条目带的链式组（去重，不含零值），供调用方只在需要时读成员倍率；
// 没有这类条目（绝大多数上报）返回 nil。
func (p PreparedTraffic) ChainGroups() []uuid.UUID {
	var ids []uuid.UUID
	seen := map[uuid.UUID]bool{}
	for _, e := range p.entries {
		if e.ChainCode != 0 && e.ChainGroup != uuid.Nil && !seen[e.ChainGroup] {
			seen[e.ChainGroup] = true
			ids = append(ids, e.ChainGroup)
		}
	}
	return ids
}

// ServiceBytes 是这份上报里 uid <= 0 的条目（服务账号，如入口链式的内部链路节点）按节点合计的字节，
// 供调用方另记（这些条目在 RecordTraffic 里算不合规、只留档不扣费）。单条超过上限的不算；没有这类条目返回 nil。
func (p PreparedTraffic) ServiceBytes() map[uuid.UUID][2]int64 {
	var out map[uuid.UUID][2]int64
	for _, e := range p.entries {
		if e.UID > 0 || e.Upload > maxTrafficEntryBytes || e.Download > maxTrafficEntryBytes {
			continue
		}
		if out == nil {
			out = map[uuid.UUID][2]int64{}
		}
		b := out[e.NodeID]
		b[0], b[1] = satAdd(b[0], int64(e.Upload)), satAdd(b[1], int64(e.Download))
		out[e.NodeID] = b
	}
	return out
}

// TrafficResult 是一份上报入账的结果。
type TrafficResult struct {
	// Replay 为真表示同一份已入账过（摘要相同），这次什么都没写
	Replay bool
	// NodeBytes 是合规条目（含名单外）按节点的实际字节（上行 + 下行，饱和加法）；只有字节 > 0 的节点
	NodeBytes map[uuid.UUID]int64
}

// RecordTraffic 在调用方事务里入账一份上报：rates 是这台服务器上各节点此刻的计费倍率（不在里面的节点算不合规），
// factors 是入口链式的成员倍率（入口节点 → (组, 编号) → 倍率，可为 nil），编号非 0 的条目按 节点倍率 × 成员倍率 计费，
// now 是入账时刻（留档的 received_at，小时汇总按它的整点）。
//
// 顺序：留档（UNIQUE(server_id, report_id) 下 ON CONFLICT DO NOTHING）→ 扣量（subscription：配额行 → 流量包 → 按日用量）→
// 两张小时汇总（一条语句）。同一 (服务器, report_id) 重复到达且摘要相同回 Replay；摘要不同回 ErrTrafficReportConflict。
// 倍率 decimal 向零截断（每个节点上每个用户的每个成员一次）。名单外（m）与不合规的条目照样留档、计入留档的计数，不扣费。
func (s *Service) RecordTraffic(ctx context.Context, serverID uuid.UUID, p PreparedTraffic, rates map[uuid.UUID]decimal.Decimal,
	factors ChainFactors, m Membership, now time.Time) (TrafficResult, error) {
	// 上限按订阅合计判，先把用户号换成订阅（宽限期里一份订阅有两个号）
	var uids []int64
	seen := make(map[int64]bool, len(p.entries))
	for _, e := range p.entries {
		if e.UID > 0 && !seen[e.UID] {
			seen[e.UID] = true
			uids = append(uids, e.UID)
		}
	}
	owners, err := s.charger.SubscriptionIDsByNodeUIDs(ctx, uids)
	if err != nil {
		return TrafficResult{}, err
	}
	t := tallyTraffic(p.entries, rates, factors, m, owners)

	inserted, err := s.repo.InsertTrafficReport(ctx, repo.TrafficReportRow{
		ServerID: serverID, ReportID: p.reportID, ReceivedAt: now,
		EntriesJSON: p.entriesJSON, ContentSHA256: p.digest, EntryCount: len(p.entries),
		UploadBytes: t.Upload, DownloadBytes: t.Download, InvalidCount: t.Invalid, UnlistedCount: t.Unlisted,
	})
	if err != nil {
		return TrafficResult{}, err
	}
	if !inserted {
		existing, found, err := s.repo.TrafficReportDigest(ctx, serverID, p.reportID)
		if err != nil {
			return TrafficResult{}, err
		}
		if !found {
			return TrafficResult{}, errors.New("usage: 流量上报编号冲突却查不到原件")
		}
		if existing == p.digest {
			return TrafficResult{Replay: true}, nil // 重放：已入账过，不再扣
		}
		// server_id 已由 gRPC 鉴权拦截器挂在流 ctx 的 logger 上
		plog.From(ctx).Error("同一上报编号内容不同，不入账", zap.String("report_id", p.reportID),
			zap.String("existing_sha256", existing), zap.String("new_sha256", p.digest))
		return TrafficResult{}, ErrTrafficReportConflict
	}

	subs, err := s.charger.ChargeTraffic(ctx, t.charges())
	if err != nil {
		return TrafficResult{}, err
	}
	nodes, users := t.hourlyRows(subs)
	if err := s.repo.AddTrafficHourly(ctx, now.Truncate(time.Hour), nodes, users); err != nil {
		return TrafficResult{}, err
	}

	out := TrafficResult{NodeBytes: make(map[uuid.UUID]int64, len(t.Nodes))}
	for nodeID, usage := range t.Nodes {
		if b := satAdd(usage.Upload, usage.Download); b > 0 {
			out.NodeBytes[nodeID] = b
		}
	}
	return out, nil
}
