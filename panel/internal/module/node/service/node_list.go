package service

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"go.uber.org/zap"

	catalogsvc "github.com/aegispanel/aegis/internal/module/catalog/service"
	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

var nodeListStates = []string{"", "all", "online", "offline", "disabled", "retired", "cert"}

const nodeSearchMax = 120

// nodeListExtras 是一页节点批量取来的附加读数，按 id 查。
type nodeListExtras struct {
	live      map[uuid.UUID]NodeLiveStat          // 节点 id →
	metrics   map[uuid.UUID]ServerMetricsSnapshot // 服务器 id →
	seqs      map[uuid.UUID]int32                 // 服务器 id → active 身份 seq
	usage     map[uuid.UUID]catalogsvc.PoolUsage  // 池 id →
	desired   map[uuid.UUID]string                // 节点 id → 期望配置文档 SHA-256
	livePlans map[uuid.UUID][]string              // 池 id → 在用套餐名（去重升序）
	// 节点 id → 面板生成配置文档失败的记录：这些节点不在下发的文档里，节点端会停掉其入站，列表显示为失败。
	configSkips map[uuid.UUID]configSkip
}

// QueryNodes 返回后台节点列表的一页与筛选后的总数；只读，ListNodePage 一次，
// 非空页再做固定条数的批量读（在线与流量、最新指标、身份序号、池套餐引用与在用版本、期望配置文档），与页大小无关；
// granted_plans 来自池的在用套餐绑定（在售或有人在用的版本所属套餐名，去重升序）。
func (s *Service) QueryNodes(ctx context.Context, q NodeQuery) ([]NodeRow, int64, error) {
	q.Search = strings.TrimSpace(q.Search)
	if utf8.RuneCountInString(q.Search) > nodeSearchMax {
		return nil, 0, errs.Invalid(map[string]string{"q": "搜索词太长"})
	}
	if !slices.Contains(nodeListStates, q.State) {
		return nil, 0, errs.Invalid(map[string]string{"state": "只能是 all、online、offline、disabled、retired、cert 之一"})
	}
	if q.State != "" {
		q.IncludeRetired = true
	}
	q.Tag = strings.TrimSpace(q.Tag)
	var tagFilter string
	if q.Tag != "" {
		tag, ok := NormalizeNodeTag(q.Tag)
		if !ok {
			return nil, 0, errs.Invalid(map[string]string{"tag": "标签最多 16 个字、不能含控制字符"})
		}
		tagFilter = tag
	}
	if s.catalog == nil || s.inUse == nil {
		return nil, 0, errPoolPortMissing
	}

	now := s.now()
	rows, total, err := s.repo.ListNodePage(ctx, repo.NodeListFilter{
		IncludeRetired:     q.IncludeRetired,
		State:              q.State,
		CertIPDeadline:     now.Add(CertExpiringIP),
		CertDomainDeadline: now.Add(CertExpiringDomain),
		Search:             q.Search,
		Tag:                tagFilter,
		ID:                 q.ID,
		Limit:              q.Limit,
		Offset:             q.Offset,
		Detail:             q.ID != nil,
	})
	if err != nil {
		return nil, 0, err
	}

	var extras nodeListExtras
	if len(rows) > 0 {
		extras, err = s.nodeListExtrasFor(ctx, rows)
		if err != nil {
			return nil, 0, err
		}
	}
	out := make([]NodeRow, 0, len(rows)) // 空页也编成 []
	for _, row := range rows {
		out = append(out, nodeRowFromList(row, now, q.ID != nil, extras))
	}
	return out, total, nil
}

// dedupeUUIDs 返回排序去重后的副本。
func dedupeUUIDs(ids []uuid.UUID) []uuid.UUID {
	if len(ids) == 0 {
		return ids
	}
	ids = slices.Clone(ids)
	slices.SortFunc(ids, compareUUID)
	return slices.Compact(ids)
}

// nodeListExtrasFor 对一页节点做固定条数的批量读，不逐行查。
func (s *Service) nodeListExtrasFor(ctx context.Context, rows []repo.NodeListRow) (nodeListExtras, error) {
	var nodeIDs, serverIDs, poolIDs []uuid.UUID
	for _, row := range rows {
		nodeIDs = append(nodeIDs, row.ID)
		if row.ServerID != nil {
			serverIDs = append(serverIDs, *row.ServerID)
		}
		for _, p := range listPools(row) {
			poolIDs = append(poolIDs, p.ID)
		}
	}
	serverIDs = dedupeUUIDs(serverIDs)
	poolIDs = dedupeUUIDs(poolIDs)

	live, err := s.NodeLiveStats(ctx, nodeIDs)
	if err != nil {
		return nodeListExtras{}, err
	}
	metrics, err := s.LatestServerMetrics(ctx, serverIDs)
	if err != nil {
		return nodeListExtras{}, err
	}
	seqs, err := s.repo.ActiveIdentitySeqs(ctx, serverIDs, s.identityNow())
	if err != nil {
		return nodeListExtras{}, err
	}
	usage, err := s.catalog.PoolUsage(ctx, poolIDs)
	if err != nil {
		return nodeListExtras{}, err
	}
	livePlans, err := s.livePlansFromUsage(ctx, usage)
	if err != nil {
		return nodeListExtras{}, err
	}

	desired := make(map[uuid.UUID]string)
	// 单个节点的文档拼不出来（协议配置不是对象等）由 configSkips 带回，那一行显示为失败；
	// 这里的 err 是读配置行或路由层的库错误：不让整个列表 500，否则连去修它的页面都打不开；
	// 记警告，期望摘要留空，生效状态退回只看节点回报。
	configs, skips, err := s.serverConfigsWithSkips(ctx, serverIDs)
	if err != nil {
		plog.From(ctx).Warn("节点列表读期望配置失败，生效状态只看节点回报", zap.Error(err))
		configs, skips = nil, nil
	}
	for _, docs := range configs {
		for _, doc := range docs {
			desired[doc.NodeID] = doc.SHA256
		}
	}
	return nodeListExtras{
		live:        live,
		metrics:     metrics,
		seqs:        seqs,
		usage:       usage,
		desired:     desired,
		livePlans:   livePlans,
		configSkips: skips,
	}, nil
}

// livePlanNames 计算每个池的在售或有人在用的套餐名列表（去重升序）。
// usage 为空或池无在用绑定时返回空切片。
func livePlanNames(usage map[uuid.UUID]catalogsvc.PoolUsage, inUse map[uuid.UUID]bool) map[uuid.UUID][]string {
	out := make(map[uuid.UUID][]string, len(usage))
	for pid, u := range usage {
		seen := make(map[string]bool)
		var names []string
		for _, b := range u.Bindings {
			if b.OnSale || anyInUse(b.VersionIDs, inUse) {
				if !seen[b.PlanName] {
					seen[b.PlanName] = true
					names = append(names, b.PlanName)
				}
			}
		}
		if names == nil {
			names = []string{}
		} else {
			slices.Sort(names)
		}
		out[pid] = names
	}
	return out
}

func anyInUse(ids []uuid.UUID, inUse map[uuid.UUID]bool) bool {
	if inUse == nil {
		return false
	}
	for _, id := range ids {
		if inUse[id] {
			return true
		}
	}
	return false
}

// nodeRowFromList 把一行读模型转成 NodeRow：心跳取所在服务器的，下发说明按 nodeDeliveryVerdict；
// 在线、指标、身份序号、池绑套餐与期望摘要从 nodeListExtras 填。
func nodeRowFromList(row repo.NodeListRow, now time.Time, detail bool, x nodeListExtras) NodeRow {
	hb := row.ServerLastHeartbeatAt
	stale := hb == nil || now.Sub(*hb) >= NodeStaleAfter

	pools := listPools(row)
	poolActive := false
	poolBound := false
	var grantedPlans []string
	for _, p := range pools {
		if p.Status == "active" {
			poolActive = true
		}
		if names := x.livePlans[p.ID]; len(names) > 0 {
			poolBound = true
			for _, n := range names {
				if !slices.Contains(grantedPlans, n) {
					grantedPlans = append(grantedPlans, n)
				}
			}
		}
	}
	everSeen := hb != nil
	beatFresh := everSeen && now.Sub(*hb) < nodeDeliveryFreshWindow

	var desired *string
	if sha, ok := x.desired[row.ID]; ok {
		desired = &sha
	}

	facts := nodeDeliveryFacts{
		Bound:           row.ServerID != nil,
		Serving:         row.ServingStatus,
		Pooled:          len(pools) > 0,
		PoolActive:      poolActive,
		PoolBound:       poolBound,
		EverSeen:        everSeen,
		BeatFresh:       beatFresh,
		Deliverable:     row.Deliverable,
		ServerReady:     row.ServerReady,
		Degraded:        nodeDegraded(row),
		TrafficExceeded: row.TrafficExceededAt != nil,
	}
	delivered, note := nodeDeliveryVerdict(facts)
	eff, fail := nodeEffectiveState(row, desired)
	if sk, ok := x.configSkips[row.ID]; ok {
		eff, fail = configSkipState(sk, now)
	}

	nr := NodeRow{
		ID:                  row.ID,
		NodeNo:              row.NodeNo,
		RowVersion:          row.RowVersion,
		Name:                row.Name,
		ServingStatus:       row.ServingStatus,
		ServerID:            row.ServerID,
		AllowStandaloneSale: row.AllowStandaloneSale,
		RelayOnly:           row.RelayOnly,
		ServerName:          row.ServerName,
		Pools:               pools,
		AgentVersion:        row.AgentVersion,
		Hostname:            row.Hostname,
		PublicIPv4:          row.PublicIPv4,
		CPUCores:            row.CPUCores,
		MemoryMB:            row.MemoryMB,
		DiskGB:              row.DiskGB,
		LastHeartbeatAt:     hb,
		Stale:               stale,
		Delivered:           delivered,
		DeliveryNote:        note,
		CreatedAt:           row.CreatedAt,
		Movable:             nodeMovableState(row.ServingStatus),
		NodeType:            row.NodeType,
		ServerHost:          row.ServerHost,
		ServerPort:          row.ServerPort,
		DisplayName:         row.DisplayName,
		CountryCode:         row.CountryCode,
		City:                nodeCity(row),
		SortOrder:           row.SortOrder,
		EffectiveState:      eff,
		LastApplyFailure:    fail,
		RuntimeStatus:       row.RuntimeStatus,
		RuntimeReason:       row.RuntimeReason,
		RuntimeStateAt:      row.RuntimeStateAt,
		RuntimeReasonNode:   row.RuntimeReasonNode,
		DeliveryDegraded:    nodeDegraded(row),
		GrantedPlans:        []string{},
		Tags:                decodeNodeTags(row.Tags),
		SpeedLimitKbps:      row.SpeedLimitKbps,
		Traffic: NodeTrafficLimit{
			LimitBytes: row.TrafficLimitBytes,
			ResetDay:   row.TrafficResetDay,
			UsedBytes:  row.TrafficUsedBytes,
			ResetAt:    row.TrafficResetAt,
			ExceededAt: row.TrafficExceededAt,
		},
		RateSchedule: decodeRateScheduleInputs(row.RateSchedule),
		RelayCount:   row.RelayCount,
		ECHEnabled:   row.ECHEnabled,
	}
	if row.CertStateAt != nil {
		nr.Cert = &NodeCertState{
			Identifier:  row.CertIdentifier,
			NotAfter:    row.CertNotAfter,
			ErrorCode:   row.CertErrorCode,
			ErrorDetail: row.CertErrorDetail,
			NextAttempt: row.CertNextAttemptAt,
			ReportedAt:  *row.CertStateAt,
		}
	}
	if row.RealityCheckedAt != nil {
		// 库里 nodes_reality_state_shape 保证有检测时间就有其余结果列
		nr.RealityTarget = &NodeRealityState{
			CheckedAt: *row.RealityCheckedAt, ErrorCode: row.RealityErrorCode,
			TLS13: valueOf(row.RealityTLS13), HybridOK: valueOf(row.RealityHybridOK), H2: valueOf(row.RealityH2),
			Group: valueOf(row.RealityGroup), HandshakeMS: valueOf(row.RealityHandshakeMS),
		}
	}

	if live, ok := x.live[row.ID]; ok {
		nr.OnlineUsers = live.OnlineUsers
		nr.OnlineIPs = live.OnlineIPs
		nr.TrafficBytes24h = live.TrafficBytes24h
	}
	if row.ServerID != nil {
		sid := *row.ServerID
		if m, ok := x.metrics[sid]; ok {
			cpu := m.CPUPercent
			nr.CPUPercent = &cpu
			nr.MemPercent = m.MemPercent
			at := m.At
			nr.MetricsAt = &at
		}
		if seq, ok := x.seqs[sid]; ok {
			v := int64(seq)
			nr.IdentitySerial = &v
		}
	}
	if len(grantedPlans) > 0 {
		slices.Sort(grantedPlans)
		nr.GrantedPlans = grantedPlans
	}

	if detail {
		raw := "{}"
		if row.ProtocolConfig != nil && *row.ProtocolConfig != "" {
			raw = *row.ProtocolConfig
		}
		redacted := protocol.Redact(json.RawMessage(raw))
		var warns []string
		if row.NodeType != nil {
			warns = protocol.Warnings(*row.NodeType, json.RawMessage(raw))
		}
		if len(warns) == 0 {
			warns = nil
		}
		nr.Detail = &NodeDetail{
			TrafficRate:           row.TrafficRate,
			ProtocolConfig:        redacted,
			ProtocolSchemaVersion: row.ProtocolSchemaVersion,
			ConfigValidatedAt:     row.ConfigValidatedAt,
			Warnings:              warns,
		}
	}
	return nr
}

// listPools 解出列表行里节点所属的权限组（读库已按名称排序）；库里写的是合法 JSON，解不出来当没有。
func listPools(row repo.NodeListRow) []NodePoolRef {
	out := []NodePoolRef{}
	if row.Pools == "" || row.Pools == "[]" {
		return out
	}
	var raw []struct {
		ID     uuid.UUID `json:"id"`
		Name   string    `json:"name"`
		Status string    `json:"status"`
	}
	if err := json.Unmarshal([]byte(row.Pools), &raw); err != nil {
		return out
	}
	for _, p := range raw {
		out = append(out, NodePoolRef{ID: p.ID, Name: p.Name, Status: p.Status})
	}
	return out
}

// valueOf 取指针的值，nil 取零值。
func valueOf[T any](p *T) T {
	var zero T
	if p != nil {
		return *p
	}
	return zero
}

// nodeCity 是节点显示用的城市：所在服务器的地区代码与节点的国家代码相同时取服务器的城市，否则空串。
func nodeCity(row repo.NodeListRow) string {
	if row.CountryCode == nil || row.ServerRegionCode == nil || row.ServerCity == nil || *row.CountryCode != *row.ServerRegionCode {
		return ""
	}
	return *row.ServerCity
}
