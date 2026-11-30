package repo

// 后台节点列表的读模型。

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// NodeListFilter 是后台节点列表的筛选（service 已校验）。
type NodeListFilter struct {
	IncludeRetired     bool
	State              string    // ''/all/online/offline/disabled/retired/cert
	CertIPDeadline     time.Time // State 为 cert 时由 service 按 now 算好：IP 证书快到期的门槛
	CertDomainDeadline time.Time // 同上：域名证书快到期的门槛
	Search             string
	ID                 *uuid.UUID
	Tag                string
	Limit              int
	Offset             int
	Detail             bool // true 时读 protocol_config，否则该列给 NULL
}

// NodeListRow 是后台节点列表的一行读模型：节点本身加所在服务器、权限组的展示字段。
type NodeListRow struct {
	ID                    uuid.UUID  `gorm:"column:id"`
	NodeNo                int64      `gorm:"column:node_no"`
	RowVersion            int64      `gorm:"column:row_version"`
	Name                  string     `gorm:"column:name"`
	ServingStatus         string     `gorm:"column:serving_status"`
	ServerID              *uuid.UUID `gorm:"column:server_id"`
	AllowStandaloneSale   bool       `gorm:"column:allow_standalone_sale"`
	RelayOnly             bool       `gorm:"column:relay_only"`
	ServerName            *string    `gorm:"column:server_name"`
	ServerStatus          *string    `gorm:"column:server_status"`
	ServerLastHeartbeatAt *time.Time `gorm:"column:server_last_heartbeat_at"`
	ServerRegionCode      *string    `gorm:"column:server_region_code"`
	ServerCity            *string    `gorm:"column:server_city"`
	// Pools 是节点所属权限组的 JSON 数组文本（[{"id","name","status"}]，按名称排序），空数组是没划进任何组
	Pools                 string          `gorm:"column:pools"`
	AgentVersion          *string         `gorm:"column:agent_version"`
	Hostname              *string         `gorm:"column:hostname"`
	PublicIPv4            *string         `gorm:"column:public_ipv4"`
	CPUCores              *int            `gorm:"column:cpu_cores"`
	MemoryMB              *int            `gorm:"column:memory_mb"`
	DiskGB                *int            `gorm:"column:disk_gb"`
	NodeType              *string         `gorm:"column:node_type"`
	ServerHost            *string         `gorm:"column:server_host"`
	ServerPort            *int            `gorm:"column:server_port"`
	DisplayName           *string         `gorm:"column:display_name"`
	CountryCode           *string         `gorm:"column:country_code"`
	SortOrder             int             `gorm:"column:sort_order"`
	CreatedAt             time.Time       `gorm:"column:created_at"`
	RuntimeStatus         *string         `gorm:"column:runtime_status"`
	RuntimeReason         *string         `gorm:"column:runtime_reason"`
	RuntimeStateAt        *time.Time      `gorm:"column:runtime_state_at"`
	RuntimeReasonNode     *string         `gorm:"column:runtime_reason_node"`
	CertIdentifier        *string         `gorm:"column:cert_identifier"`
	CertNotAfter          *time.Time      `gorm:"column:cert_not_after"`
	CertErrorCode         *string         `gorm:"column:cert_error_code"`
	CertErrorDetail       *string         `gorm:"column:cert_error_detail"`
	CertNextAttemptAt     *time.Time      `gorm:"column:cert_next_attempt_at"`
	CertStateAt           *time.Time      `gorm:"column:cert_state_at"`
	RealityCheckedAt      *time.Time      `gorm:"column:reality_checked_at"`
	RealityErrorCode      *string         `gorm:"column:reality_error_code"`
	RealityTLS13          *bool           `gorm:"column:reality_tls13"`
	RealityHybridOK       *bool           `gorm:"column:reality_hybrid_ok"`
	RealityGroup          *int            `gorm:"column:reality_group"`
	RealityH2             *bool           `gorm:"column:reality_h2"`
	RealityHandshakeMS    *int            `gorm:"column:reality_handshake_ms"`
	AppliedConfigSHA256   *string         `gorm:"column:applied_config_sha256"`
	ApplyFailedSHA256     *string         `gorm:"column:apply_failed_sha256"`
	ApplyFailedReason     *string         `gorm:"column:apply_failed_reason"`
	ApplyFailedDetail     *string         `gorm:"column:apply_failed_detail"`
	ApplyFailedAt         *time.Time      `gorm:"column:apply_failed_at"`
	TrafficRate           decimal.Decimal `gorm:"column:traffic_rate"`
	ProtocolConfig        *string         `gorm:"column:protocol_config"`
	ProtocolSchemaVersion int             `gorm:"column:protocol_schema_version"`
	ConfigValidatedAt     *time.Time      `gorm:"column:config_validated_at"`
	ServerReady           bool            `gorm:"column:server_ready"`
	Deliverable           bool            `gorm:"column:deliverable"`
	Tags                  string          `gorm:"column:tags"`
	TrafficLimitBytes     *int64          `gorm:"column:traffic_limit_bytes"`
	TrafficResetDay       *int            `gorm:"column:traffic_reset_day"`
	SpeedLimitKbps        *int            `gorm:"column:speed_limit_kbps"`
	TrafficUsedBytes      int64           `gorm:"column:traffic_used_bytes"`
	TrafficResetAt        time.Time       `gorm:"column:traffic_reset_at"`
	TrafficExceededAt     *time.Time      `gorm:"column:traffic_exceeded_at"`
	RateSchedule          string          `gorm:"column:rate_schedule"`
	RelayCount            int             `gorm:"column:relay_count"`
	ECHEnabled            bool            `gorm:"column:ech_enabled"`
	Total                 int64           `gorm:"column:total"`
}

// nodeListFilterSQL 按筛选拼 WHERE（节点别名 n、服务器别名 s），只拼用到的条件。
func nodeListFilterSQL(f NodeListFilter) (string, []any) {
	// 入口链式组的内部链路节点不进后台节点列表（它们由链式组管，页面上看链式组）
	conds := []string{"n.deleted_at IS NULL", "NOT EXISTS (SELECT 1 FROM chain_members lk WHERE lk.link_node_id = n.id)"}
	args := []any{}
	if !f.IncludeRetired {
		conds = append(conds, "n.serving_status <> 'retired'")
	}
	switch f.State {
	case "all":
		conds = append(conds, "n.serving_status <> 'retired'")
	case "online":
		conds = append(conds, "n.serving_status = 'active' AND s.last_heartbeat_at >= now() - interval '90 seconds'")
	case "offline":
		conds = append(conds, "n.serving_status = 'active' AND (s.last_heartbeat_at IS NULL OR s.last_heartbeat_at < now() - interval '90 seconds')")
	case "disabled":
		conds = append(conds, "n.serving_status IN ('draft', 'disabled')")
	case "retired":
		conds = append(conds, "n.serving_status = 'retired'")
	case "cert":
		conds = append(conds, CertAttentionBaseCond+" AND ("+CertFailingCond+" OR ("+CertExpiringCond+"))")
		args = append(args, f.CertIPDeadline, f.CertDomainDeadline)
	}
	if f.Search != "" {
		conds = append(conds, `strpos(lower(concat_ws(' ', n.name, n.display_name, s.name, n.country_code, n.node_type, n.server_host, n.node_no::text)), lower(?::text)) > 0`)
		args = append(args, f.Search)
	}
	if f.ID != nil {
		conds = append(conds, "n.id = ?")
		args = append(args, *f.ID)
	}
	if f.Tag != "" {
		conds = append(conds, "n.tags @> jsonb_build_array(?::text)")
		args = append(args, f.Tag)
	}
	return strings.Join(conds, " AND "), args
}

// nodeListCountRow 是另数总数时的一行。
type nodeListCountRow struct {
	N int64 `gorm:"column:n"`
}

// ListNodePage 取后台节点列表的一页与筛选后的总数：先在 nodes 上取一页 id，再只对这一页拼读模型。
func (r *Repo) ListNodePage(ctx context.Context, f NodeListFilter) ([]NodeListRow, int64, error) {
	where, args := nodeListFilterSQL(f)
	protoCol := "NULL::text"
	if f.Detail {
		protoCol = "n.protocol_config::text"
	}
	q := `WITH page AS MATERIALIZED (
  SELECT n.id, n.sort_order, n.node_no, count(*) OVER () AS total
    FROM nodes n LEFT JOIN servers s ON s.id = n.server_id
   WHERE ` + where + `
   ORDER BY n.sort_order, n.node_no, n.id
   LIMIT ? OFFSET ?)
SELECT n.id, n.node_no, n.row_version, n.name, n.serving_status, n.server_id, n.allow_standalone_sale, n.relay_only,
       s.name AS server_name, s.status AS server_status, s.last_heartbeat_at AS server_last_heartbeat_at,
       s.region_code AS server_region_code, s.city AS server_city,
       (SELECT coalesce(jsonb_agg(jsonb_build_object('id', p.id, 'name', p.name, 'status', p.status) ORDER BY p.name, p.id), '[]'::jsonb)
          FROM node_pool_members m JOIN node_pools p ON p.id = m.pool_id WHERE m.node_id = n.id)::text AS pools,
       s.agent_version, s.hostname, host(s.public_ipv4) AS public_ipv4, s.cpu_cores, s.memory_mb, s.disk_gb,
       n.node_type, n.server_host, n.server_port, n.display_name, n.country_code, n.sort_order, n.created_at,
       n.runtime_status, n.runtime_reason, n.runtime_state_at, ro.name AS runtime_reason_node,
       n.cert_identifier, n.cert_not_after, n.cert_error_code, n.cert_error_detail, n.cert_next_attempt_at, n.cert_state_at,
       n.reality_checked_at, n.reality_error_code, n.reality_tls13, n.reality_hybrid_ok, n.reality_group, n.reality_h2,
       n.reality_handshake_ms,
       n.applied_config_sha256, n.apply_failed_sha256, n.apply_failed_reason, n.apply_failed_detail, n.apply_failed_at,
       n.traffic_rate, ` + protoCol + ` AS protocol_config, n.protocol_schema_version, n.config_validated_at,
       COALESCE(s.status = 'ready' AND s.deleted_at IS NULL, false) AS server_ready,
       COALESCE((` + DeliverableNodeCond + `), false) AS deliverable,
       n.tags::text AS tags, n.traffic_limit_bytes, n.traffic_reset_day, n.traffic_used_bytes, n.traffic_reset_at,
       n.traffic_exceeded_at, n.traffic_rate_schedule::text AS rate_schedule, n.speed_limit_kbps,
       (SELECT count(*) FROM node_relays r WHERE r.parent_node_id = n.id)::int AS relay_count,
       EXISTS (SELECT 1 FROM node_ech_keys k WHERE k.node_id = n.id AND k.superseded_at IS NULL) AS ech_enabled,
       pg.total
  FROM page pg JOIN nodes n ON n.id = pg.id
  LEFT JOIN servers s ON s.id = n.server_id
  LEFT JOIN nodes ro ON ro.id = n.runtime_reason_node_id
 ORDER BY pg.sort_order, pg.node_no, pg.id`
	pageArgs := append(append([]any{}, args...), f.Limit, f.Offset)
	var rows []NodeListRow
	if err := r.d.Conn(ctx).Raw(q, pageArgs...).Scan(&rows).Error; err != nil {
		return nil, 0, err
	}
	if len(rows) > 0 {
		return rows, rows[0].Total, nil
	}
	rows = []NodeListRow{}
	if f.Offset <= 0 {
		return rows, 0, nil
	}
	// 页越界：按同样的筛选另数一次总数，前端据此回到有效页
	var c nodeListCountRow
	err := r.d.Conn(ctx).Raw(
		"SELECT count(*) AS n FROM nodes n LEFT JOIN servers s ON s.id = n.server_id WHERE "+where, args...,
	).Scan(&c).Error
	if err != nil {
		return nil, 0, err
	}
	return rows, c.N, nil
}
