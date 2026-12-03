package handler

// 节点后台接口的请求与响应 DTO（JSON 形状对齐前端 screens/nodes/schemas.ts）。

import (
	"bytes"
	"encoding/json"
	"net"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/protocol"
	"github.com/aegispanel/aegis/internal/module/node/service"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// ---------------------------------------------------------------------------
// 请求
// ---------------------------------------------------------------------------

// nodeOptString 区分「没给」「给了 null」「给了字符串」：UnmarshalJSON 被调用即 Set。
type nodeOptString struct {
	Set   bool
	Value *string
}

// UnmarshalJSON 实现 json.Unmarshaler。
func (o *nodeOptString) UnmarshalJSON(b []byte) error {
	o.Set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		o.Value = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	o.Value = &s
	return nil
}

type nodeCreateRequest struct {
	Name                string                 `json:"name"`
	ServerID            string                 `json:"server_id"`
	PoolIDs             []string               `json:"pool_ids"`
	NodeType            string                 `json:"node_type"`
	ServerHost          string                 `json:"server_host"`
	ServerPort          int                    `json:"server_port"`
	TrafficRate         *float64               `json:"traffic_rate"`
	DisplayName         string                 `json:"display_name"`
	CountryCode         string                 `json:"country_code"`
	ProtocolConfig      json.RawMessage        `json:"protocol_config"`
	SortOrder           int                    `json:"sort_order"`
	Tags                []string               `json:"tags"`
	TrafficLimitBytes   *int64                 `json:"traffic_limit_bytes"`
	TrafficResetDay     *int                   `json:"traffic_reset_day"`
	SpeedLimitKbps      *int                   `json:"speed_limit_kbps"`
	TrafficRateSchedule []nodeRateRangeRequest `json:"traffic_rate_schedule"`
	// Activate 为真时建好后立即上线（显示）；上线条件不满足时节点照常保存为草稿，原因放进 warnings。
	Activate bool `json:"activate"`
}

type nodePatchRequest struct {
	RowVersion          int64                   `json:"row_version"`
	Name                *string                 `json:"name"`
	PoolIDs             *[]string               `json:"pool_ids"`
	NodeType            *string                 `json:"node_type"`
	ServerHost          *string                 `json:"server_host"`
	ServerPort          *int                    `json:"server_port"`
	TrafficRate         *float64                `json:"traffic_rate"`
	DisplayName         *string                 `json:"display_name"`
	CountryCode         nodeOptString           `json:"country_code"`
	AllowStandaloneSale *bool                   `json:"allow_standalone_sale"`
	RelayOnly           *bool                   `json:"relay_only"`
	ProtocolConfig      json.RawMessage         `json:"protocol_config"`
	Tags                *[]string               `json:"tags"`
	TrafficLimitBytes   nodeOptInt64            `json:"traffic_limit_bytes"`
	TrafficResetDay     nodeOptInt              `json:"traffic_reset_day"`
	SpeedLimitKbps      nodeOptInt              `json:"speed_limit_kbps"`
	TrafficRateSchedule *[]nodeRateRangeRequest `json:"traffic_rate_schedule"`
}

// nodeBindRequest 是绑定 / 改绑服务器的请求体：server_port 不给就沿用节点已有端口。
type nodeBindRequest struct {
	ServerID   string `json:"server_id"`
	ServerPort *int   `json:"server_port"`
	RowVersion int64  `json:"row_version"`
	Reason     string `json:"reason"`
}

// nodeUnbindRequest 是解绑服务器的请求体。
type nodeUnbindRequest struct {
	RowVersion int64  `json:"row_version"`
	Reason     string `json:"reason"`
}

type nodeOrderItemRequest struct {
	ID         string `json:"id"`
	RowVersion int64  `json:"row_version"`
	SortOrder  int    `json:"sort_order"`
}

type nodeReorderRequest struct {
	Items []nodeOrderItemRequest `json:"items"`
}

type nodeVersionRefRequest struct {
	ID         string `json:"id"`
	RowVersion int64  `json:"row_version"`
}

type nodeStatusBatchRequest struct {
	Items         []nodeVersionRefRequest `json:"items"`
	ServingStatus string                  `json:"serving_status"`
	Reason        string                  `json:"reason"`
}

type nodeActivateRequest struct {
	RowVersion int64 `json:"row_version"`
}

// nodeCopyRequest 是复制节点的请求体；name 留空由后端取「原名 副本」。
type nodeCopyRequest struct {
	Name string `json:"name"`
}

// nodeDeleteRequest：expected_refund 是预检里看到的退款合计（分），服务端重算对不上回 409；没有退款时可省略。
type nodeDeleteRequest struct {
	RowVersion     int64  `json:"row_version"`
	Reason         string `json:"reason"`
	ExpectedRefund int64  `json:"expected_refund"`
}

// nodeParseOptionalID 解析请求体里可空的 uuid 字段：空串返回 nil，格式不对回 422。
func nodeParseOptionalID(field, raw string) (*uuid.UUID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return nil, errs.Invalid(map[string]string{field: "格式不正确"})
	}
	return &id, nil
}

// nodeParsePoolIDs 解析请求体里的权限组 id 列表；格式不对回 422 pool_ids。
func nodeParsePoolIDs(raw []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(raw))
	for _, r := range raw {
		id, err := uuid.Parse(strings.TrimSpace(r))
		if err != nil {
			return nil, errs.Invalid(map[string]string{"pool_ids": "权限组 ID 格式不正确"})
		}
		out = append(out, id)
	}
	return out, nil
}

// nodePoolRefResponse 是节点所属的一个权限组（列表行用）。
type nodePoolRefResponse struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Status string    `json:"status"`
}

func nodePoolRefsFrom(in []service.NodePoolRef) []nodePoolRefResponse {
	out := make([]nodePoolRefResponse, len(in))
	for i, p := range in {
		out[i] = nodePoolRefResponse{ID: p.ID, Name: p.Name, Status: p.Status}
	}
	return out
}

// nodeParseRequiredID 解析请求体里必填的 uuid 字段。
func nodeParseRequiredID(field, raw string) (uuid.UUID, error) {
	id, err := nodeParseOptionalID(field, raw)
	if err != nil {
		return uuid.Nil, err
	}
	if id == nil {
		return uuid.Nil, errs.Invalid(map[string]string{field: "必填"})
	}
	return *id, nil
}

// nodeIsJSONNull 报告原始 JSON 是不是字面量 null。
func nodeIsJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// nodeJSONObject 解析原始 JSON 为对象；不是对象（缺席、null、数组、标量）返回 false。
func nodeJSONObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if len(bytes.TrimSpace(raw)) == 0 || nodeIsJSONNull(raw) {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

// ---------------------------------------------------------------------------
// 响应
// ---------------------------------------------------------------------------

type nodeApplyFailureResponse struct {
	Phase  string    `json:"phase"`
	Detail string    `json:"detail"`
	At     time.Time `json:"at"`
}

// nodeCertResponse 是节点入站证书状态。mode：有标识符即自动申请（acme），否则手填（file）。
type nodeCertResponse struct {
	Mode           string     `json:"mode"`
	Identifier     *string    `json:"identifier"`
	IdentifierKind *string    `json:"identifier_kind"` // "ip" / "domain"；没有标识符为 null
	NotAfter       *time.Time `json:"not_after"`
	ErrorCode      *string    `json:"error_code"`
	ErrorDetail    *string    `json:"error_detail"`
	NextAttemptAt  *time.Time `json:"next_attempt_at"`
	ReportedAt     time.Time  `json:"reported_at"`
}

// nodeRealityResponse 是节点端对 REALITY 目标站的握手自测（nodeRealitySchema）；只在后台出，用户端与订阅不出。
type nodeRealityResponse struct {
	CheckedAt   time.Time `json:"checked_at"`
	ErrorCode   *string   `json:"error_code"`
	TLS13       bool      `json:"tls13"`
	HybridOK    bool      `json:"hybrid_ok"`
	Group       int       `json:"group"`
	H2          bool      `json:"h2"`
	HandshakeMS int       `json:"handshake_ms"`
}

func nodeRealityFrom(r *service.NodeRealityState) *nodeRealityResponse {
	if r == nil {
		return nil
	}
	return &nodeRealityResponse{
		CheckedAt: r.CheckedAt, ErrorCode: r.ErrorCode, TLS13: r.TLS13, HybridOK: r.HybridOK,
		Group: r.Group, H2: r.H2, HandshakeMS: r.HandshakeMS,
	}
}

// nodeRowResponse 是后台节点列表的一行（nodeRowSchema）。没有健康分与配置代数：配置是否生效看
// effective_state（按配置文档 SHA-256 比）。
type nodeRowResponse struct {
	ID                  uuid.UUID                 `json:"id"`
	NodeNo              int64                     `json:"node_no"`
	RowVersion          int64                     `json:"row_version"`
	Name                string                    `json:"name"`
	ServingStatus       string                    `json:"serving_status"`
	ServerID            *uuid.UUID                `json:"server_id"`
	ServerName          *string                   `json:"server_name"`
	Pools               []nodePoolRefResponse     `json:"pools"`
	AgentVersion        *string                   `json:"agent_version"`
	Hostname            *string                   `json:"hostname"`
	PublicIPv4          *string                   `json:"public_ipv4"`
	CPUCores            *int                      `json:"cpu_cores"`
	MemoryMB            *int                      `json:"memory_mb"`
	DiskGB              *int                      `json:"disk_gb"`
	LastHeartbeatAt     *time.Time                `json:"last_heartbeat_at"`
	Stale               bool                      `json:"stale"`
	DeliveredToUsers    bool                      `json:"delivered_to_users"`
	DeliveryNote        string                    `json:"delivery_note"`
	IdentitySerial      *int64                    `json:"identity_serial"`
	Movable             bool                      `json:"movable"`
	CreatedAt           time.Time                 `json:"created_at"`
	NodeType            *string                   `json:"node_type"`
	ServerHost          *string                   `json:"server_host"`
	ServerPort          *int                      `json:"server_port"`
	DisplayName         *string                   `json:"display_name"`
	CountryCode         *string                   `json:"country_code"`
	RegionCode          *string                   `json:"region_code"` // 显示用的地区，= country_code
	City                string                    `json:"city"`        // 所在服务器的城市，只在服务器地区与 country_code 相同时给，否则空串
	AllowStandaloneSale bool                      `json:"allow_standalone_sale"`
	RelayOnly           bool                      `json:"relay_only"`
	SortOrder           int                       `json:"sort_order"`
	OnlineUsers         int                       `json:"online_users"`
	OnlineIPs           int                       `json:"online_ips"`
	TrafficBytes24h     int64                     `json:"traffic_bytes_24h"`
	CPUPercent          *float64                  `json:"cpu_percent"`
	MemPercent          *float64                  `json:"mem_percent"`
	MetricsAt           *time.Time                `json:"metrics_at"`
	GrantedPlans        []string                  `json:"granted_plans"`
	EffectiveState      string                    `json:"effective_state"`
	LastApplyFailure    *nodeApplyFailureResponse `json:"last_apply_failure"`
	RuntimeStatus       *string                   `json:"runtime_status"`
	RuntimeReason       *string                   `json:"runtime_reason"`
	RuntimeStateAt      *time.Time                `json:"runtime_state_at"`
	RuntimeReasonNode   *string                   `json:"runtime_reason_node"`
	Cert                *nodeCertResponse         `json:"cert"`
	RealityTarget       *nodeRealityResponse      `json:"reality_target"`
	DeliveryDegraded    bool                      `json:"delivery_degraded"`
	Tags                []string                  `json:"tags"`
	Traffic             nodeTrafficLimitResponse  `json:"traffic"`
	SpeedLimitKbps      *int                      `json:"speed_limit_kbps"`
	TrafficRateSchedule []nodeRateRangeResponse   `json:"traffic_rate_schedule"`
	RelayCount          int                       `json:"relay_count"`
	ECHEnabled          bool                      `json:"ech_enabled"`
}

// nodeDetailResponse 是单取（?id=）时的一行：列表行加编辑字段（nodeDetailSchema）。
type nodeDetailResponse struct {
	nodeRowResponse
	TrafficRate           float64         `json:"traffic_rate"`
	ProtocolConfig        json.RawMessage `json:"protocol_config"`
	ProtocolSchemaVersion int             `json:"protocol_schema_version"`
	ConfigValidatedAt     *time.Time      `json:"config_validated_at"`
	Warnings              []string        `json:"warnings,omitempty"`
}

type nodesListResponse struct {
	Nodes []nodeRowResponse `json:"nodes"`
	Total int64             `json:"total"`
}

type nodesDetailResponse struct {
	Nodes []nodeDetailResponse `json:"nodes"`
	Total int64                `json:"total"`
}

// adminNodeResponse 是节点写接口回的节点（adminNodeSchema）。
type adminNodeResponse struct {
	ID                    uuid.UUID                `json:"id"`
	RowVersion            int64                    `json:"row_version"`
	Name                  string                   `json:"name"`
	ServerID              *uuid.UUID               `json:"server_id"`
	PoolIDs               []uuid.UUID              `json:"pool_ids"`
	ServingStatus         string                   `json:"serving_status"`
	NodeType              *string                  `json:"node_type"`
	ServerHost            *string                  `json:"server_host"`
	ServerPort            *int                     `json:"server_port"`
	TrafficRate           float64                  `json:"traffic_rate"`
	DisplayName           *string                  `json:"display_name"`
	CountryCode           *string                  `json:"country_code"`
	AllowStandaloneSale   bool                     `json:"allow_standalone_sale"`
	RelayOnly             bool                     `json:"relay_only"`
	ProtocolConfig        json.RawMessage          `json:"protocol_config"`
	ProtocolSchemaVersion int                      `json:"protocol_schema_version"`
	ConfigValidatedAt     *time.Time               `json:"config_validated_at"`
	SortOrder             int                      `json:"sort_order"`
	CreatedAt             time.Time                `json:"created_at"`
	UpdatedAt             time.Time                `json:"updated_at"`
	Warnings              []string                 `json:"warnings,omitempty"`
	Tags                  []string                 `json:"tags"`
	Traffic               nodeTrafficLimitResponse `json:"traffic"`
	SpeedLimitKbps        *int                     `json:"speed_limit_kbps"`
	TrafficRateSchedule   []nodeRateRangeResponse  `json:"traffic_rate_schedule"`
}

// nodeProtocolFieldResponse 是协议表单上一个字段的显示元数据。
type nodeProtocolFieldResponse struct {
	Path         string              `json:"path"`
	Label        string              `json:"label"`
	Advanced     bool                `json:"advanced,omitempty"`
	ShowIf       map[string][]string `json:"show_if,omitempty"`
	Default      any                 `json:"default,omitempty"`
	Placeholder  string              `json:"placeholder,omitempty"`
	OptionLabels map[string]string   `json:"option_labels,omitempty"`
}

// nodeProtocolSchemaResponse 是一种协议的 schema（protocolSchemaSchema）。
type nodeProtocolSchemaResponse struct {
	NodeType            string                      `json:"node_type"`
	Version             int                         `json:"version"`
	Status              string                      `json:"status"`
	Required            []string                    `json:"required"`
	AllowedProperties   []string                    `json:"allowed_properties"`
	Methods             []string                    `json:"methods,omitempty"`
	Enums               map[string][]string         `json:"enums,omitempty"`
	PropertyTypes       map[string]string           `json:"property_types,omitempty"`
	SensitiveProperties []string                    `json:"sensitive_properties,omitempty"`
	Hints               map[string]string           `json:"hints,omitempty"`
	Note                string                      `json:"note,omitempty"`
	Fields              []nodeProtocolFieldResponse `json:"fields,omitempty"`
}

type nodeProtocolSchemasResponse struct {
	Schemas []nodeProtocolSchemaResponse `json:"schemas"`
}

type nodeOKUpdatedResponse struct {
	OK      bool `json:"ok"`
	Updated int  `json:"updated"`
}

type nodeBatchStatusResponse struct {
	OK            bool   `json:"ok"`
	Updated       int    `json:"updated"`
	ServingStatus string `json:"serving_status"`
}

type nodeRealityKeypairResponse struct {
	PrivateKey string `json:"private_key"`
	PublicKey  string `json:"public_key"`
	ShortID    string `json:"short_id"`
	Hint       string `json:"hint"`
}

type nodeDeletedResponse struct {
	Deleted bool `json:"deleted"`
}

// nodeCertFrom 把 service 的证书状态转成响应 DTO。
func nodeCertFrom(c *service.NodeCertState) *nodeCertResponse {
	if c == nil {
		return nil
	}
	mode := "file"
	var kind *string
	if c.Identifier != nil && *c.Identifier != "" {
		mode = "acme"
		if net.ParseIP(*c.Identifier) != nil {
			k := "ip"
			kind = &k
		} else {
			k := "domain"
			kind = &k
		}
	}
	return &nodeCertResponse{
		Mode:           mode,
		Identifier:     c.Identifier,
		IdentifierKind: kind,
		NotAfter:       c.NotAfter,
		ErrorCode:      c.ErrorCode,
		ErrorDetail:    c.ErrorDetail,
		NextAttemptAt:  c.NextAttempt,
		ReportedAt:     c.ReportedAt,
	}
}

// nodeRowFrom 把 service 的列表行转成响应。
func nodeRowFrom(r service.NodeRow) nodeRowResponse {
	out := nodeRowResponse{
		ID:                  r.ID,
		NodeNo:              r.NodeNo,
		RowVersion:          r.RowVersion,
		Name:                r.Name,
		ServingStatus:       r.ServingStatus,
		ServerID:            r.ServerID,
		ServerName:          r.ServerName,
		Pools:               nodePoolRefsFrom(r.Pools),
		AgentVersion:        r.AgentVersion,
		Hostname:            r.Hostname,
		PublicIPv4:          r.PublicIPv4,
		CPUCores:            r.CPUCores,
		MemoryMB:            r.MemoryMB,
		DiskGB:              r.DiskGB,
		LastHeartbeatAt:     r.LastHeartbeatAt,
		Stale:               r.Stale,
		DeliveredToUsers:    r.Delivered,
		DeliveryNote:        r.DeliveryNote,
		CreatedAt:           r.CreatedAt,
		NodeType:            r.NodeType,
		ServerHost:          r.ServerHost,
		ServerPort:          r.ServerPort,
		DisplayName:         r.DisplayName,
		CountryCode:         r.CountryCode,
		RegionCode:          r.CountryCode,
		City:                r.City,
		AllowStandaloneSale: r.AllowStandaloneSale,
		RelayOnly:           r.RelayOnly,
		SortOrder:           r.SortOrder,
		IdentitySerial:      r.IdentitySerial,
		Movable:             r.Movable,
		OnlineUsers:         r.OnlineUsers,
		OnlineIPs:           r.OnlineIPs,
		TrafficBytes24h:     r.TrafficBytes24h,
		CPUPercent:          r.CPUPercent,
		MemPercent:          r.MemPercent,
		MetricsAt:           r.MetricsAt,
		GrantedPlans:        r.GrantedPlans,
		EffectiveState:      r.EffectiveState,
		RuntimeStatus:       r.RuntimeStatus,
		RuntimeReason:       r.RuntimeReason,
		RuntimeStateAt:      r.RuntimeStateAt,
		RuntimeReasonNode:   r.RuntimeReasonNode,
		DeliveryDegraded:    r.DeliveryDegraded,
		Tags:                r.Tags,
		Traffic:             nodeTrafficLimitFrom(r.Traffic),
		SpeedLimitKbps:      r.SpeedLimitKbps,
		TrafficRateSchedule: nodeRateRangesFrom(r.RateSchedule),
		RelayCount:          r.RelayCount,
		ECHEnabled:          r.ECHEnabled,
	}
	if out.Tags == nil {
		out.Tags = []string{}
	}
	if out.GrantedPlans == nil {
		out.GrantedPlans = []string{}
	}
	if f := r.LastApplyFailure; f != nil {
		out.LastApplyFailure = &nodeApplyFailureResponse{Phase: f.Phase, Detail: f.Detail, At: f.At}
	}
	out.Cert = nodeCertFrom(r.Cert)
	out.RealityTarget = nodeRealityFrom(r.RealityTarget)
	return out
}

// nodeDetailFrom 把单取的行转成响应；没有 Detail 时编辑字段取零值。
func nodeDetailFrom(r service.NodeRow) nodeDetailResponse {
	out := nodeDetailResponse{nodeRowResponse: nodeRowFrom(r), ProtocolConfig: json.RawMessage("{}")}
	if d := r.Detail; d != nil {
		out.TrafficRate = d.TrafficRate.InexactFloat64()
		if len(d.ProtocolConfig) > 0 {
			out.ProtocolConfig = d.ProtocolConfig
		}
		out.ProtocolSchemaVersion = d.ProtocolSchemaVersion
		out.ConfigValidatedAt = d.ConfigValidatedAt
		out.Warnings = d.Warnings
	}
	return out
}

// adminNodeFrom 把写接口回的节点转成响应。
func adminNodeFrom(n service.AdminNode) adminNodeResponse {
	cfg := n.ProtocolConfig
	if len(cfg) == 0 {
		cfg = json.RawMessage("{}")
	}
	var warnings []string
	if len(n.Warnings) > 0 {
		warnings = n.Warnings
	}
	out := adminNodeResponse{
		ID:                    n.ID,
		RowVersion:            n.RowVersion,
		Name:                  n.Name,
		ServerID:              n.ServerID,
		PoolIDs:               n.PoolIDs,
		ServingStatus:         n.ServingStatus,
		NodeType:              n.NodeType,
		ServerHost:            n.ServerHost,
		ServerPort:            n.ServerPort,
		TrafficRate:           n.TrafficRate.InexactFloat64(),
		DisplayName:           n.DisplayName,
		CountryCode:           n.CountryCode,
		AllowStandaloneSale:   n.AllowStandaloneSale,
		RelayOnly:             n.RelayOnly,
		ProtocolConfig:        cfg,
		ProtocolSchemaVersion: n.ProtocolSchemaVersion,
		ConfigValidatedAt:     n.ConfigValidatedAt,
		SortOrder:             n.SortOrder,
		CreatedAt:             n.CreatedAt,
		UpdatedAt:             n.UpdatedAt,
		Warnings:              warnings,
		Tags:                  n.Tags,
		Traffic:               nodeTrafficLimitFrom(n.Traffic),
		SpeedLimitKbps:        n.SpeedLimitKbps,
		TrafficRateSchedule:   nodeRateRangesFrom(n.RateSchedule),
	}
	if out.Tags == nil {
		out.Tags = []string{}
	}
	return out
}

// nodeProtocolSchemaFrom 把协议 schema 转成响应；required、allowed_properties 恒为数组。
func nodeProtocolSchemaFrom(s protocol.Schema) nodeProtocolSchemaResponse {
	required := s.Required
	if required == nil {
		required = []string{}
	}
	allowed := s.AllowedProperties
	if allowed == nil {
		allowed = []string{}
	}
	return nodeProtocolSchemaResponse{
		NodeType:            s.NodeType,
		Version:             s.Version,
		Status:              s.Status,
		Required:            required,
		AllowedProperties:   allowed,
		Methods:             s.Methods,
		Enums:               s.Enums,
		PropertyTypes:       s.PropertyTypes,
		SensitiveProperties: s.SensitiveProperties,
		Hints:               s.Hints,
		Note:                s.Note,
		Fields:              nodeProtocolFieldsFrom(s.Fields),
	}
}

func nodeProtocolFieldsFrom(fields []protocol.FormField) []nodeProtocolFieldResponse {
	if len(fields) == 0 {
		return nil
	}
	out := make([]nodeProtocolFieldResponse, len(fields))
	for i, f := range fields {
		out[i] = nodeProtocolFieldResponse{
			Path:         f.Path,
			Label:        f.Label,
			Advanced:     f.Advanced,
			ShowIf:       f.ShowIf,
			Default:      f.Default,
			Placeholder:  f.Placeholder,
			OptionLabels: f.OptionLabels,
		}
	}
	return out
}

// nodeParseRouteGroupIDs 解析批量修改里要加入 / 移出的路由组 id（field 是出错时的字段名）。
func nodeParseRouteGroupIDs(field string, raw []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, 0, len(raw))
	for _, r := range raw {
		id, err := uuid.Parse(strings.TrimSpace(r))
		if err != nil {
			return nil, errs.Invalid(map[string]string{field: "路由组 ID 格式不正确"})
		}
		out = append(out, id)
	}
	return out, nil
}
