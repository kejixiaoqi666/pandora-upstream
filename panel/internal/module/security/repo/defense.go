package repo

// 节点防御层上报的入库与保留期清理（迁移 00071_node_defense.sql、00122_node_defense_hourly_v2.sql）。

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// DefenseBatch 标识一份报告：同一 (服务器, boot_id) 下批次号只增不减，比水位小或相等的批次是重发或乱序的旧批，不入账。
type DefenseBatch struct {
	ServerID   uuid.UUID
	BootID     string
	BatchSeq   int64
	ReceivedAt time.Time
}

// DefenseEventRow 是一批里一个 (来源, 场景, 入站, 子原因) 的汇总，只进小时汇总（JSON 标签给 jsonb_to_recordset 用）。
type DefenseEventRow struct {
	Source        string    `json:"source"`
	Scenario      int16     `json:"scenario"`
	Inbound       string    `json:"inbound"`
	Detail        int16     `json:"detail"`
	Count         int32     `json:"count"`
	FirstAt       time.Time `json:"first_at"`
	LastAt        time.Time `json:"last_at"`
	Level         int16     `json:"level"`
	Authenticated bool      `json:"authenticated"`
	ObserveOnly   bool      `json:"observe_only"`
	// 源端口规律摘要（迁移 00076）。
	PortPairs int32 `json:"port_pairs"`
	PortSame  int32 `json:"port_same"`
	PortSeq   int32 `json:"port_seq"`
	// 窗口内不同凭据数（同键合并取最大）与「来源是节点配置的基础设施网段」标记（迁移 00122）。
	DistinctCredentials int16 `json:"distinct_credentials"`
	Infrastructure      bool  `json:"infrastructure"`
}

// DefenseStatusRow 是一台服务器最近一份报告带来的统计。
type DefenseStatusRow struct {
	ServerID            uuid.UUID
	BootID              string
	ReportedAt          time.Time
	Mode                string
	TrackedSources      int32
	ThrottledHandshakes int64
	RefusedFallbacks    int64
	Tarpitted           int64
	UDPObserved         int64
	WouldDegrade        int64
	WouldTarpit         int64
	DegradedEvents      int64
	Panics              int64
	Tripped             bool
	DroppedBuckets      int64
	EffectiveLevels     string
	AppliedRevision     int64
	RulesSeq            int64
	RulesActive         int32
	RulesRejected       int64
	BreakerTrips        int64
	RuleDrops           int64
	WouldRuleDrop       int64
	GreyApplied         int64
	WouldGrey           int64
	KernelFW            string
	KernelFWScanFlags   int64
}

// AdvanceDefenseWatermark 在调用方的事务里把这个进程的水位推到 b.BatchSeq。批次号不比水位大（重发、乱序的旧批）返回 false，
// 调用方不再入账。ON CONFLICT 的更新会锁住水位行，同一进程的两批并发入账在这里串行，小时汇总不会双计。
func (r *Repo) AdvanceDefenseWatermark(ctx context.Context, b DefenseBatch) (bool, error) {
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_watermarks AS w (server_id, boot_id, last_seq, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (server_id, boot_id) DO UPDATE
		   SET last_seq = EXCLUDED.last_seq, updated_at = EXCLUDED.updated_at
		 WHERE w.last_seq < EXCLUDED.last_seq`,
		b.ServerID, b.BootID, b.BatchSeq, b.ReceivedAt)
	return res.RowsAffected == 1, res.Error
}

// AddDefenseHourly 把一批的行累加进小时汇总，在调用方的事务里。rows 里 (来源, 场景, 入站, 子原因) 不得重复（调用方已合并）。
// 按行的 last_at 落小时；一条 INSERT … ON CONFLICT 不能两次碰同一行，所以先在库里按小时表的键聚合。
func (r *Repo) AddDefenseHourly(ctx context.Context, serverID uuid.UUID, rows []DefenseEventRow) error {
	if len(rows) == 0 {
		return nil
	}
	j, err := jsonArray(rows)
	if err != nil {
		return err
	}
	return r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_hourly AS h (hour_start, server_id, source, scenario, inbound, detail, event_count, max_level,
		                                      authenticated, observe_only, port_pairs, port_same, port_seq, distinct_credentials, infrastructure)
		SELECT date_trunc('hour', c.last_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC', ?::uuid, c.source::inet, c.scenario, c.inbound, c.detail,
		       sum(c.count)::bigint, max(c.level), bool_or(c.authenticated), bool_and(c.observe_only),
		       sum(c.port_pairs)::bigint, sum(c.port_same)::bigint, sum(c.port_seq)::bigint,
		       max(c.distinct_credentials), bool_or(c.infrastructure)
		  FROM jsonb_to_recordset(?::jsonb)
		       AS c(source text, scenario smallint, inbound text, detail smallint, count integer, last_at timestamptz, level smallint,
		            authenticated boolean, observe_only boolean, port_pairs integer, port_same integer, port_seq integer,
		            distinct_credentials smallint, infrastructure boolean)
		 GROUP BY 1, 3, 4, 5, 6
		 ORDER BY 1, 3, 4, 5, 6
		ON CONFLICT (hour_start, server_id, source, scenario, inbound, detail) DO UPDATE
		   SET port_pairs           = h.port_pairs + EXCLUDED.port_pairs,
		       port_same            = h.port_same + EXCLUDED.port_same,
		       port_seq             = h.port_seq + EXCLUDED.port_seq,
		       event_count          = h.event_count + EXCLUDED.event_count,
		       max_level            = GREATEST(h.max_level, EXCLUDED.max_level),
		       authenticated        = h.authenticated OR EXCLUDED.authenticated,
		       observe_only         = h.observe_only AND EXCLUDED.observe_only,
		       distinct_credentials = GREATEST(h.distinct_credentials, EXCLUDED.distinct_credentials),
		       infrastructure       = h.infrastructure OR EXCLUDED.infrastructure`,
		serverID, j).Error
}

// UpsertDefenseStatus 记这台服务器最近一份报告的统计；比库里更旧的报告（reported_at 更早）不覆盖。
func (r *Repo) UpsertDefenseStatus(ctx context.Context, s DefenseStatusRow) error {
	return r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_status AS d
		  (server_id, boot_id, reported_at, mode, tracked_sources, throttled_handshakes, refused_fallbacks, tarpitted, udp_observed,
		   would_degrade, would_tarpit, degraded_events, panics, tripped, dropped_buckets, effective_levels, applied_revision,
		   rules_seq, rules_active, rules_rejected, breaker_trips, rule_drops, would_rule_drop, grey_applied, would_grey,
		   kernel_fw, kernel_fw_scan_flags)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (server_id) DO UPDATE SET
		  boot_id = EXCLUDED.boot_id, reported_at = EXCLUDED.reported_at, mode = EXCLUDED.mode,
		  tracked_sources = EXCLUDED.tracked_sources, throttled_handshakes = EXCLUDED.throttled_handshakes,
		  refused_fallbacks = EXCLUDED.refused_fallbacks, tarpitted = EXCLUDED.tarpitted, udp_observed = EXCLUDED.udp_observed,
		  would_degrade = EXCLUDED.would_degrade, would_tarpit = EXCLUDED.would_tarpit, degraded_events = EXCLUDED.degraded_events,
		  panics = EXCLUDED.panics, tripped = EXCLUDED.tripped,
		  effective_levels = EXCLUDED.effective_levels, applied_revision = EXCLUDED.applied_revision,
		  rules_seq = EXCLUDED.rules_seq, rules_active = EXCLUDED.rules_active, rules_rejected = EXCLUDED.rules_rejected,
		  breaker_trips = EXCLUDED.breaker_trips, rule_drops = EXCLUDED.rule_drops, would_rule_drop = EXCLUDED.would_rule_drop,
		  grey_applied = EXCLUDED.grey_applied, would_grey = EXCLUDED.would_grey,
		  kernel_fw = EXCLUDED.kernel_fw, kernel_fw_scan_flags = EXCLUDED.kernel_fw_scan_flags,
		  dropped_buckets = CASE WHEN d.boot_id = EXCLUDED.boot_id THEN d.dropped_buckets + EXCLUDED.dropped_buckets ELSE EXCLUDED.dropped_buckets END
		 WHERE d.reported_at <= EXCLUDED.reported_at`,
		s.ServerID, s.BootID, s.ReportedAt, s.Mode, s.TrackedSources, s.ThrottledHandshakes, s.RefusedFallbacks, s.Tarpitted,
		s.UDPObserved, s.WouldDegrade, s.WouldTarpit, s.DegradedEvents, s.Panics, s.Tripped, s.DroppedBuckets,
		s.EffectiveLevels, s.AppliedRevision,
		s.RulesSeq, s.RulesActive, s.RulesRejected, s.BreakerTrips, s.RuleDrops, s.WouldRuleDrop, s.GreyApplied, s.WouldGrey,
		s.KernelFW, s.KernelFWScanFlags).Error
}

// PurgeDefenseWatermarks 删一批 updated_at 早于 before 的水位（最多 batch 行）：这么久没动的进程早已换代，再来的旧批按年龄拒收。
func (r *Repo) PurgeDefenseWatermarks(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM node_defense_watermarks w
		 USING (SELECT server_id, boot_id
		          FROM node_defense_watermarks
		         WHERE updated_at < ?
		         ORDER BY updated_at
		         LIMIT ?) d
		 WHERE w.server_id = d.server_id AND w.boot_id = d.boot_id`,
		before, batch)
	return res.RowsAffected, res.Error
}

// PurgeDefenseHourly 删一批 hour_start 早于 before 的小时汇总行（最多 batch 行）。
func (r *Repo) PurgeDefenseHourly(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM node_defense_hourly h
		 USING (SELECT hour_start, server_id, source, scenario, inbound, detail
		          FROM node_defense_hourly
		         WHERE hour_start < ?
		         ORDER BY hour_start
		         LIMIT ?) d
		 WHERE h.hour_start = d.hour_start AND h.server_id = d.server_id AND h.source = d.source AND h.scenario = d.scenario
		   AND h.inbound = d.inbound AND h.detail = d.detail`,
		before, batch)
	return res.RowsAffected, res.Error
}

// RollupDefenseDaily 从小时汇总重算 [from, to) 覆盖到的每一天（UTC）的按天汇总（迁移 00122 的 node_defense_daily），可重复执行。
// 来源的角色按「这一天、这台服务器」定：标过基础设施的算基础设施，否则认证成功过的算认证过，其余是陌生。
// 按天汇总永久保留，是小时汇总过了保留期之后仅剩的长期数据。
func (r *Repo) RollupDefenseDaily(ctx context.Context, from, to time.Time) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		INSERT INTO node_defense_daily AS d (day, server_id, role, event_count, source_count)
		SELECT day, server_id, role, sum(events)::bigint, count(*)::bigint
		  FROM (SELECT (hour_start AT TIME ZONE 'UTC')::date AS day, server_id, source,
		               CASE WHEN bool_or(infrastructure) THEN 'infrastructure'
		                    WHEN bool_or(authenticated) THEN 'authenticated'
		                    ELSE 'stranger' END AS role,
		               sum(event_count) AS events
		          FROM node_defense_hourly
		         WHERE hour_start >= date_trunc('day', ?::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' AND hour_start < ?
		         GROUP BY 1, 2, 3) s
		 GROUP BY day, server_id, role
		ON CONFLICT (day, server_id, role) DO UPDATE
		   SET event_count = EXCLUDED.event_count, source_count = EXCLUDED.source_count
		 WHERE d.event_count IS DISTINCT FROM EXCLUDED.event_count OR d.source_count IS DISTINCT FROM EXCLUDED.source_count`,
		from, to)
	return res.RowsAffected, res.Error
}

// DefenseScenarioRow 是窗口内一个场景的合计。
type DefenseScenarioRow struct {
	Scenario int16 `gorm:"column:scenario"`
	Events   int64 `gorm:"column:events"`
	Sources  int64 `gorm:"column:sources"`
}

// DefenseHourRow 是窗口内一个小时的合计。
type DefenseHourRow struct {
	Hour    time.Time `gorm:"column:hour"`
	Events  int64     `gorm:"column:events"`
	Sources int64     `gorm:"column:sources"`
}

// DefenseSourceRow 是窗口内一个来源的合计。Scenarios 是场景编号数组（库里 array_agg）。
type DefenseSourceRow struct {
	Source      string    `gorm:"column:source"`
	Events      int64     `gorm:"column:events"`
	MaxLevel    int16     `gorm:"column:max_level"`
	Scenarios   string    `gorm:"column:scenarios"`
	Servers     int64     `gorm:"column:servers"`
	FirstSeen   time.Time `gorm:"column:first_seen"`
	LastSeen    time.Time `gorm:"column:last_seen"`
	ObserveOnly bool      `gorm:"column:observe_only"`
}

// DefenseTotalsRow 是窗口内的总量，按来源角色分三栏：基础设施（节点配置的网段，中转入口与探针，背后是别人的客户端，不算疑点）、
// 认证过（节点上认证成功过的，多半是真用户）、陌生（两者都不是，来源排行只看它们）。一个来源既是基础设施又认证过按基础设施算。
type DefenseTotalsRow struct {
	Events                int64 `gorm:"column:events"`
	Sources               int64 `gorm:"column:sources"`
	AuthenticatedEvents   int64 `gorm:"column:authenticated_events"`
	AuthenticatedSources  int64 `gorm:"column:authenticated_sources"`
	InfrastructureEvents  int64 `gorm:"column:infrastructure_events"`
	InfrastructureSources int64 `gorm:"column:infrastructure_sources"`
	StrangerEvents        int64 `gorm:"column:stranger_events"`
	StrangerSources       int64 `gorm:"column:stranger_sources"`
	ObserveOnlyEvents     int64 `gorm:"column:observe_only_events"`
	// Level1..3 是陌生来源里节点把它升到过的最高级别分布。
	Level1 int64 `gorm:"column:level1"`
	Level2 int64 `gorm:"column:level2"`
	Level3 int64 `gorm:"column:level3"`
}

// DefenseInboundRow 是窗口内一个入站（节点）被碰的合计。Inbound 是节点 id 文本；节点已删时 NodeName 为空。
type DefenseInboundRow struct {
	Inbound     string `gorm:"column:inbound"`
	NodeName    string `gorm:"column:node_name"`
	Events      int64  `gorm:"column:events"`
	Sources     int64  `gorm:"column:sources"`
	Strangers   int64  `gorm:"column:strangers"`
	Servers     int64  `gorm:"column:servers"`
	TopScenario int16  `gorm:"column:top_scenario"`
}

// DefenseServerRow 是一台服务器最近一份报告的状态。
type DefenseServerRow struct {
	ServerID            uuid.UUID `gorm:"column:server_id"`
	ServerName          string    `gorm:"column:server_name"`
	BootID              string    `gorm:"column:boot_id"`
	ReportedAt          time.Time `gorm:"column:reported_at"`
	Mode                string    `gorm:"column:mode"`
	TrackedSources      int64     `gorm:"column:tracked_sources"`
	ThrottledHandshakes int64     `gorm:"column:throttled_handshakes"`
	RefusedFallbacks    int64     `gorm:"column:refused_fallbacks"`
	Tarpitted           int64     `gorm:"column:tarpitted"`
	UDPObserved         int64     `gorm:"column:udp_observed"`
	WouldDegrade        int64     `gorm:"column:would_degrade"`
	WouldTarpit         int64     `gorm:"column:would_tarpit"`
	DegradedEvents      int64     `gorm:"column:degraded_events"`
	Panics              int64     `gorm:"column:panics"`
	Tripped             bool      `gorm:"column:tripped"`
	DroppedBuckets      int64     `gorm:"column:dropped_buckets"`
	EffectiveLevels     string    `gorm:"column:effective_levels"`
	AppliedRevision     int64     `gorm:"column:applied_revision"`
	RulesSeq            int64     `gorm:"column:rules_seq"`
	RulesActive         int32     `gorm:"column:rules_active"`
	RulesRejected       int64     `gorm:"column:rules_rejected"`
	BreakerTrips        int64     `gorm:"column:breaker_trips"`
	RuleDrops           int64     `gorm:"column:rule_drops"`
	WouldRuleDrop       int64     `gorm:"column:would_rule_drop"`
	GreyApplied         int64     `gorm:"column:grey_applied"`
	WouldGrey           int64     `gorm:"column:would_grey"`
	KernelFW            string    `gorm:"column:kernel_fw"`
	KernelFWScanFlags   int64     `gorm:"column:kernel_fw_scan_flags"`
}

// DefenseStrangerSources 读 since 之后事件最多的 topN 个陌生来源：窗口内认证成功过的（多半是真用户）与
// 基础设施网段（中转入口、探针，背后是别人的客户端）都不在内。总览排行与决策引擎的候选都从这里取。
func (r *Repo) DefenseStrangerSources(ctx context.Context, since time.Time, topN int) ([]DefenseSourceRow, error) {
	var out []DefenseSourceRow
	err := r.d.Conn(ctx).Raw(`
		SELECT host(source) AS source, sum(event_count)::bigint AS events, max(max_level) AS max_level,
		       array_to_string(array_agg(DISTINCT scenario ORDER BY scenario), ',') AS scenarios,
		       count(DISTINCT server_id)::bigint AS servers, min(hour_start) AS first_seen, max(hour_start) AS last_seen,
		       bool_and(observe_only) AS observe_only
		  FROM node_defense_hourly WHERE hour_start >= ?
		 GROUP BY source
		HAVING NOT bool_or(authenticated) AND NOT bool_or(infrastructure)
		 ORDER BY events DESC, source
		 LIMIT ?`, since, topN).Scan(&out).Error
	return out, err
}

// DefenseAuthenticatedSources 从 sources 里挑出 since 之后在任一节点认证成功过的来源。
// 决策引擎用它看比画像窗口更长的历史：中转出口背后是大量真用户，成功记录只在恰好同一小时有事件时才留下，
// 画像窗口一滑过最后那条成功记录，整台中转就会被当成陌生来源。
func (r *Repo) DefenseAuthenticatedSources(ctx context.Context, since time.Time, sources []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(sources) == 0 {
		return out, nil
	}
	var rows []string
	err := r.d.Conn(ctx).Raw(`
		SELECT DISTINCT host(source) FROM node_defense_hourly
		 WHERE hour_start >= ? AND authenticated AND host(source) IN ?`, since, sources).Scan(&rows).Error
	for _, s := range rows {
		out[s] = true
	}
	return out, err
}

// DefenseOverview 是总览页要的全部读数。
type DefenseOverview struct {
	Totals    DefenseTotalsRow
	Scenarios []DefenseScenarioRow
	Hours     []DefenseHourRow
	Sources   []DefenseSourceRow
	Inbounds  []DefenseInboundRow
	Servers   []DefenseServerRow
}

// DefenseOverviewSince 读 since 之后的防御总览。topN 限来源候选条数（调用方再按风险排序），topInbounds 限入站表条数。
// 来源候选只含陌生来源：窗口内认证成功过的多半是真用户，基础设施网段背后是别人的客户端，都只以 totals 的计数出现。
func (r *Repo) DefenseOverviewSince(ctx context.Context, since time.Time, topN, topInbounds int) (DefenseOverview, error) {
	var out DefenseOverview
	var err error
	c := r.d.Conn(ctx)
	if err := c.Raw(`
		WITH per AS (
		  SELECT source, sum(event_count) AS events, max(max_level) AS lvl, bool_or(authenticated) AS auth, bool_or(infrastructure) AS infra,
		         sum(event_count) FILTER (WHERE observe_only) AS obs
		    FROM node_defense_hourly WHERE hour_start >= ? GROUP BY source
		)
		SELECT coalesce(sum(events), 0)::bigint AS events,
		       count(*)::bigint AS sources,
		       coalesce(sum(events) FILTER (WHERE infra), 0)::bigint AS infrastructure_events,
		       (count(*) FILTER (WHERE infra))::bigint AS infrastructure_sources,
		       coalesce(sum(events) FILTER (WHERE auth AND NOT infra), 0)::bigint AS authenticated_events,
		       (count(*) FILTER (WHERE auth AND NOT infra))::bigint AS authenticated_sources,
		       coalesce(sum(events) FILTER (WHERE NOT auth AND NOT infra), 0)::bigint AS stranger_events,
		       (count(*) FILTER (WHERE NOT auth AND NOT infra))::bigint AS stranger_sources,
		       coalesce(sum(obs), 0)::bigint AS observe_only_events,
		       (count(*) FILTER (WHERE NOT auth AND NOT infra AND lvl = 1))::bigint AS level1,
		       (count(*) FILTER (WHERE NOT auth AND NOT infra AND lvl = 2))::bigint AS level2,
		       (count(*) FILTER (WHERE NOT auth AND NOT infra AND lvl >= 3))::bigint AS level3
		  FROM per`, since).Scan(&out.Totals).Error; err != nil {
		return out, err
	}
	if err := c.Raw(`
		SELECT scenario, sum(event_count)::bigint AS events, count(DISTINCT source)::bigint AS sources
		  FROM node_defense_hourly WHERE hour_start >= ? GROUP BY scenario ORDER BY events DESC, scenario`, since).Scan(&out.Scenarios).Error; err != nil {
		return out, err
	}
	if err := c.Raw(`
		SELECT hour_start AS hour, sum(event_count)::bigint AS events, count(DISTINCT source)::bigint AS sources
		  FROM node_defense_hourly WHERE hour_start >= ? GROUP BY hour_start ORDER BY hour_start`, since).Scan(&out.Hours).Error; err != nil {
		return out, err
	}
	if out.Sources, err = r.DefenseStrangerSources(ctx, since, topN); err != nil {
		return out, err
	}
	// 按入站：先按 (入站, 来源) 定角色，再合计；主要场景取事件最多的那个。入站标签是节点 id 文本，节点名由服务层经 node 补。
	if err := c.Raw(`
		WITH rows AS (
		  SELECT inbound, source, scenario, server_id, event_count, authenticated, infrastructure
		    FROM node_defense_hourly WHERE hour_start >= ? AND inbound <> ''
		), per_src AS (
		  SELECT inbound, source, sum(event_count) AS events, bool_or(authenticated) AS auth, bool_or(infrastructure) AS infra
		    FROM rows GROUP BY inbound, source
		), per_scen AS (
		  SELECT inbound, scenario, sum(event_count) AS events FROM rows GROUP BY inbound, scenario
		), agg AS (
		  SELECT inbound, sum(events)::bigint AS events, count(*)::bigint AS sources,
		         (count(*) FILTER (WHERE NOT auth AND NOT infra))::bigint AS strangers
		    FROM per_src GROUP BY inbound
		)
		SELECT a.inbound, a.events, a.sources, a.strangers,
		       (SELECT count(DISTINCT server_id) FROM rows WHERE rows.inbound = a.inbound)::bigint AS servers,
		       (SELECT scenario FROM per_scen WHERE per_scen.inbound = a.inbound ORDER BY events DESC, scenario LIMIT 1) AS top_scenario
		  FROM agg a
		 ORDER BY a.events DESC, a.inbound
		 LIMIT ?`, since, topInbounds).Scan(&out.Inbounds).Error; err != nil {
		return out, err
	}
	if err := c.Raw(`
		SELECT d.server_id, d.reported_at, d.mode, d.tracked_sources, d.throttled_handshakes, d.refused_fallbacks,
		       d.tarpitted, d.udp_observed, d.would_degrade, d.would_tarpit, d.degraded_events, d.panics, d.tripped, d.dropped_buckets,
		       d.effective_levels, d.applied_revision,
		       d.rules_seq, d.rules_active, d.rules_rejected, d.breaker_trips, d.rule_drops, d.would_rule_drop, d.grey_applied, d.would_grey,
		       d.kernel_fw, d.kernel_fw_scan_flags
		  FROM node_defense_status d`).Scan(&out.Servers).Error; err != nil {
		return out, err
	}
	return out, nil
}

// PurgeDefenseDaily 删一批 day 早于 before（UTC 日）的按天汇总（最多 batch 行）。
func (r *Repo) PurgeDefenseDaily(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM node_defense_daily d
		 USING (SELECT day, server_id, role FROM node_defense_daily WHERE day < ?::date ORDER BY day LIMIT ?) x
		 WHERE d.day = x.day AND d.server_id = x.server_id AND d.role = x.role`,
		before.UTC().Format(time.DateOnly), batch)
	return res.RowsAffected, res.Error
}
