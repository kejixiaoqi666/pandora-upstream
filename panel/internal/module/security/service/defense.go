package service

// 节点防御层上报（特性 defense_v1）的入账。节点按时间窗汇总 (来源, 场景, 入站, 子原因)，面板在这里校验、合并，
// 按 (服务器, boot_id) 的批次号水位去重后累加进小时汇总（保留一年，retention.go）；没有原始行表。
// 报告只含来源键、场景编号、计数、时间与入站标签，不含用户标识、口令或载荷（docs/node-defense/DESIGN.md I9）。

import (
	"context"
	"errors"
	"net/netip"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/security/repo"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
)

const (
	// DefenseMaxBuckets 是一份报告的桶数上限；超过的整份拒收（节点端每份至多 2000 个）。
	DefenseMaxBuckets = 5000
	// defenseMaxScenario 是库里 scenario 列允许的最大编号；比它大的是未来场景，也照收（只要在 CHECK 范围内）。
	defenseMaxScenario = 63
	// defenseMaxDetail 是库里 detail 列允许的最大子原因编号；越界的按 0（未知）记。
	defenseMaxDetail = 63
	// defenseMaxCount 是单桶计数上限，防一个异常节点把汇总撑到溢出。
	defenseMaxCount = 1 << 30
	// defenseMaxCredentials 是单桶不同凭据数上限（节点端最多记 32 种，再多只是「很多」）。
	defenseMaxCredentials = 1 << 14
	// defenseMaxAge 是接受报告的最大年龄（按窗口结束时间）；水位 3 天没动就清掉，更旧的重发无法再去重，所以拒收。
	defenseMaxAge = 72 * time.Hour
	// defenseMaxSkew 是允许窗口结束时间比面板时钟快多少。
	defenseMaxSkew = 10 * time.Minute
)

// ErrDefenseReportInvalid 表示报告本身不合规（节点端缺陷或伪造）：不入账，也不必重发。
var ErrDefenseReportInvalid = errors.New("node: 防御上报不合规")

// DefenseBucket 是窗口内一个 (来源, 场景, 入站, 子原因) 的聚合。
type DefenseBucket struct {
	Source        netip.Addr
	Scenario      int
	Count         uint32
	FirstAt       time.Time
	LastAt        time.Time
	Inbound       string
	Level         int
	Authenticated bool
	ObserveOnly   bool
	// 源端口规律摘要（DEF-308）：相邻两次连接的比较对数、端口相同的对数、端口只大了 1～4 的对数。全 0 表示没有采样。
	PortPairs, PortSame, PortSeq uint32
	// Detail 是场景的子原因（REALITY 拒绝：不是 TLS、版本、SNI、密钥、认证、时间偏差、短 ID、客户端版本），0 = 没细分。
	Detail int
	// DistinctCredentials 是窗口内见过的不同凭据数（认证失败场景），0 = 节点没报。
	DistinctCredentials uint32
	// Infrastructure 为真表示来源落在节点配置的基础设施网段（中转入口、探针），节点已按网段折成一桶、不计分。
	Infrastructure bool
}

// DefenseStats 是节点防御层的累计计数与状态。
type DefenseStats struct {
	ThrottledHandshakes, RefusedFallbacks, Tarpitted, UDPObserved uint64
	WouldDegrade, WouldTarpit, DegradedEvents, Panics             uint64
	TrackedSources                                                uint32
	Mode                                                          string
	Tripped                                                       bool
	// EffectiveLevels 是节点上各级实际生效的状态；AppliedSettingsRevision 是节点已应用的开关修订号。
	EffectiveLevels         string
	AppliedSettingsRevision uint64
	// 规则包状态：已应用的规则包序号、有效规则数、被拒收次数、断路器触发次数、丢弃与「本来会丢」的连接数。
	AppliedRulesSeq                                       uint64
	RulesActive                                           uint32
	RulesRejected, BreakerTrips, RuleDrops, WouldRuleDrop uint64
	// 灰名单：真的抬了分数的次数与 monitor 下「本来会降级」的次数。
	GreyApplied, WouldGrey uint64
	// 内核层（root 助手 + nft）状态码与端口扫描标记累计数；空码表示节点没报（旧节点、非 Linux）。
	KernelFW          string
	KernelFWScanFlags uint64
}

// DefenseReport 是一份防御上报。
type DefenseReport struct {
	BootID         string
	BatchSeq       uint64
	WindowStart    time.Time
	WindowEnd      time.Time
	Buckets        []DefenseBucket
	Stats          DefenseStats
	DroppedBuckets uint64
}

// IngestDefense 校验、合并并落库一份防御上报。同一 (服务器, boot_id) 只收批次号比水位大的：重发与乱序的旧批忽略，状态也不更新。
func (s *Service) IngestDefense(ctx context.Context, serverID uuid.UUID, r DefenseReport) error {
	now := s.clock().UTC()
	if r.BootID == "" || len(r.BootID) > 64 || r.BatchSeq == 0 || r.BatchSeq > 1<<62 || len(r.Buckets) > DefenseMaxBuckets {
		return ErrDefenseReportInvalid
	}
	end := r.WindowEnd
	if end.IsZero() || end.Before(now.Add(-defenseMaxAge)) || end.After(now.Add(defenseMaxSkew)) {
		return ErrDefenseReportInvalid
	}
	rows := mergeDefenseBuckets(r.Buckets, now)
	batch := repo.DefenseBatch{ServerID: serverID, BootID: r.BootID, BatchSeq: int64(r.BatchSeq), ReceivedAt: now.Truncate(time.Microsecond)}
	// 监控数据，异步提交（tx.Manager.DoAsyncCommit）：断电时丢的最后零点几秒连同水位一起丢，节点不会重发，少记几条
	return s.tx.DoAsyncCommit(ctx, func(ctx context.Context) error {
		fresh, err := s.repo.AdvanceDefenseWatermark(ctx, batch)
		if err != nil || !fresh {
			return err
		}
		if err := s.repo.AddDefenseHourly(ctx, serverID, rows); err != nil {
			return err
		}
		st := r.Stats
		return s.repo.UpsertDefenseStatus(ctx, repo.DefenseStatusRow{
			ServerID: serverID, BootID: r.BootID, ReportedAt: batch.ReceivedAt, Mode: clipString(st.Mode, 16),
			TrackedSources: int32(min(st.TrackedSources, 1<<30)), ThrottledHandshakes: clampI64(st.ThrottledHandshakes), //nolint:gosec // 已封顶到 1<<30
			RefusedFallbacks: clampI64(st.RefusedFallbacks), Tarpitted: clampI64(st.Tarpitted), UDPObserved: clampI64(st.UDPObserved),
			WouldDegrade: clampI64(st.WouldDegrade), WouldTarpit: clampI64(st.WouldTarpit), DegradedEvents: clampI64(st.DegradedEvents),
			Panics: clampI64(st.Panics), Tripped: st.Tripped, DroppedBuckets: clampI64(r.DroppedBuckets),
			EffectiveLevels: clipString(st.EffectiveLevels, 96), AppliedRevision: clampI64(st.AppliedSettingsRevision),
			RulesSeq: clampI64(st.AppliedRulesSeq), RulesActive: int32(min(st.RulesActive, 1<<30)), RulesRejected: clampI64(st.RulesRejected), //nolint:gosec // 已封顶到 1<<30
			BreakerTrips: clampI64(st.BreakerTrips), RuleDrops: clampI64(st.RuleDrops), WouldRuleDrop: clampI64(st.WouldRuleDrop),
			GreyApplied: clampI64(st.GreyApplied), WouldGrey: clampI64(st.WouldGrey),
			KernelFW: kernelFWCode(st.KernelFW), KernelFWScanFlags: clampI64(st.KernelFWScanFlags),
		})
	})
}

// kernelFWCodes 是节点可以报的内核层状态码（pdnd/kernel 的 FWState*）。节点是自报数据，库里只存认识的码：
// 不认识的（新节点比面板新、被人伪造）一律存成 "unknown"，页面显示「未知」而不是把任意文字写进库。空串（节点没报）原样保留。
var kernelFWCodes = map[string]bool{
	"off": true, "idle": true, "ok": true, "truncated": true, "helper_error": true, "no_helper": true, "no_snapshot": true,
}

func kernelFWCode(s string) string {
	if s == "" || kernelFWCodes[s] {
		return s
	}
	return "unknown"
}

// mergeDefenseBuckets 把桶规整成入库行：来源按设备键口径重新规整（IPv4 单地址、IPv6 /64，不信任节点端的规整），
// 丢掉无效来源 / 场景 / 零计数，同一 (来源, 场景, 入站, 子原因) 合并，时间夹进 [now-72h, now+10min]，结果按键排序（加锁顺序稳定）。
func mergeDefenseBuckets(in []DefenseBucket, now time.Time) []repo.DefenseEventRow {
	type key struct {
		src     string
		scen    int16
		inbound string
		detail  int16
	}
	lo, hi := now.Add(-defenseMaxAge), now.Add(defenseMaxSkew)
	clamp := func(t time.Time) time.Time {
		switch {
		case t.IsZero() || t.Before(lo):
			return lo
		case t.After(hi):
			return hi
		}
		return t.UTC().Truncate(time.Microsecond)
	}
	merged := map[key]*repo.DefenseEventRow{}
	for _, b := range in {
		if !b.Source.IsValid() || b.Scenario < 1 || b.Scenario > defenseMaxScenario || b.Count == 0 {
			continue
		}
		src := usagesvc.DeviceKey(b.Source)
		detail := b.Detail
		if detail < 0 || detail > defenseMaxDetail {
			detail = 0
		}
		k := key{src: src, scen: int16(b.Scenario), inbound: clipString(b.Inbound, 64), detail: int16(detail)} //nolint:gosec // 场景、子原因都已夹在 [0, 63]
		first, last := clamp(b.FirstAt), clamp(b.LastAt)
		if last.Before(first) {
			first, last = last, first
		}
		// 下面的转换都先夹过范围：计数 ≤ defenseMaxCount（1<<30），cnt ≥ 1（上面丢了零计数），pairs ≥ same ≥ 0。
		cnt := int32(min(b.Count, defenseMaxCount)) //nolint:gosec // 见上
		lvl := int16(min(max(b.Level, 0), 5))       //nolint:gosec // 夹在 [0, 5]
		// n 个连接至多比较 n-1 对；超出的是节点缺陷或伪造，按上限截。
		pairs := int32(min(b.PortPairs, uint32(cnt-1)))  //nolint:gosec // 见上
		same := int32(min(b.PortSame, uint32(pairs)))    //nolint:gosec // 见上
		seq := int32(min(b.PortSeq, uint32(pairs-same))) //nolint:gosec // 见上
		// 不同凭据数不会超过连接数。
		creds := int16(min(b.DistinctCredentials, uint32(cnt), defenseMaxCredentials)) //nolint:gosec // 见上
		if row := merged[k]; row != nil {
			row.Count = int32(min(int64(row.Count)+int64(cnt), defenseMaxCount))           //nolint:gosec // 封顶 defenseMaxCount
			row.PortPairs = int32(min(int64(row.PortPairs)+int64(pairs), defenseMaxCount)) //nolint:gosec // 同上
			row.PortSame = int32(min(int64(row.PortSame)+int64(same), defenseMaxCount))    //nolint:gosec // 同上
			row.PortSeq = int32(min(int64(row.PortSeq)+int64(seq), defenseMaxCount))       //nolint:gosec // 同上
			if first.Before(row.FirstAt) {
				row.FirstAt = first
			}
			if last.After(row.LastAt) {
				row.LastAt = last
			}
			row.Level = max(row.Level, lvl)
			row.Authenticated = row.Authenticated || b.Authenticated
			row.ObserveOnly = row.ObserveOnly && b.ObserveOnly
			row.DistinctCredentials = max(row.DistinctCredentials, creds)
			row.Infrastructure = row.Infrastructure || b.Infrastructure
			continue
		}
		merged[k] = &repo.DefenseEventRow{
			Source: src, Scenario: k.scen, Inbound: k.inbound, Detail: k.detail, Count: cnt, FirstAt: first, LastAt: last,
			Level: lvl, Authenticated: b.Authenticated, ObserveOnly: b.ObserveOnly,
			PortPairs: pairs, PortSame: same, PortSeq: seq,
			DistinctCredentials: creds, Infrastructure: b.Infrastructure,
		}
	}
	out := make([]repo.DefenseEventRow, 0, len(merged))
	for _, row := range merged {
		// 合并后各项各自夹过上限：pairs 与 same 夹在同一个值上，same ≤ pairs 仍成立；seq 的上限不同，要再对齐一次，
		// 保证 same+seq ≤ pairs（库里有同样的 CHECK）。
		row.PortSeq = min(row.PortSeq, row.PortPairs-row.PortSame)
		out = append(out, *row)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Scenario != b.Scenario {
			return a.Scenario < b.Scenario
		}
		if a.Inbound != b.Inbound {
			return a.Inbound < b.Inbound
		}
		return a.Detail < b.Detail
	})
	return out
}

func clipString(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) > n {
		s = strings.ToValidUTF8(s[:n], "")
	}
	return s
}

func clampI64(v uint64) int64 {
	if v > 1<<62 {
		return 1 << 62
	}
	return int64(v)
}
