package handler

// 服务器后台接口的请求与响应 DTO（JSON 形状对齐前端 screens/servers/schemas.ts）。

import (
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/service"
)

// ---------------------------------------------------------------------------
// 请求
// ---------------------------------------------------------------------------

type serverCreateRequest struct {
	Name string `json:"name"`
	// 地区：region 是一段文本（「MY 吉隆坡」「马来西亚 吉隆坡」「Malaysia Kuala Lumpur」），后端识别成代码与城市；
	// 给了 region_code 或 city 就以它们为准
	Region        string  `json:"region"`
	RegionCode    *string `json:"region_code"`
	City          *string `json:"city"`
	Hostname      string  `json:"hostname"`
	DDNSHost      string  `json:"ddns_host"`
	PublicIPv4    string  `json:"public_ipv4"`
	PublicIPv6    string  `json:"public_ipv6"`
	PrivateIPv4   string  `json:"private_ipv4"`
	Architecture  string  `json:"architecture"`
	OSName        string  `json:"os_name"`
	CapacityNodes int     `json:"capacity_nodes"`
	Notes         string  `json:"notes"`
}

type serverPatchRequest struct {
	RowVersion    int64   `json:"row_version"`
	Name          *string `json:"name"`
	Region        *string `json:"region"`
	RegionCode    *string `json:"region_code"`
	City          *string `json:"city"`
	Hostname      *string `json:"hostname"`
	DDNSHost      *string `json:"ddns_host"`
	PublicIPv4    *string `json:"public_ipv4"`
	PublicIPv6    *string `json:"public_ipv6"`
	PrivateIPv4   *string `json:"private_ipv4"`
	Architecture  *string `json:"architecture"`
	OSName        *string `json:"os_name"`
	CapacityNodes *int    `json:"capacity_nodes"`
	Notes         *string `json:"notes"`
}

type serverStatusRequest struct {
	Status     string `json:"status"`
	Reason     string `json:"reason"`
	RowVersion int64  `json:"row_version"`
}

type serverDeleteRequest struct {
	RowVersion int64 `json:"row_version"`
}

type serverCutoverNodeRequest struct {
	ID         uuid.UUID `json:"id"`
	RowVersion int64     `json:"row_version"`
	FromHost   string    `json:"from_host"`
	ToHost     string    `json:"to_host"`
}

type serverCutoverRequest struct {
	RowVersion       int64                      `json:"row_version"`
	TargetInstanceID uuid.UUID                  `json:"target_instance_id"`
	Reason           string                     `json:"reason"`
	Nodes            []serverCutoverNodeRequest `json:"nodes"`
	// RevokeInstanceIDs 是切换后一并吊销接入身份的机器（可缺席或空）
	RevokeInstanceIDs []uuid.UUID `json:"revoke_instance_ids"`
}

// ---------------------------------------------------------------------------
// 响应
// ---------------------------------------------------------------------------

// serverUpgradeOptionResponse 是这台现在能不能在线升级（serverSchema.upgrade）。
type serverUpgradeOptionResponse struct {
	Preflight     *preflightResponse `json:"preflight,omitempty"`
	AutoDeferred  bool               `json:"auto_deferred,omitempty"`
	Available     bool               `json:"available"`
	TargetVersion *string            `json:"target_version"` // 没有可用发布包时 null
	Reason        *string            `json:"reason"`         // 能升级时 null
}

type preflightResponse struct {
	Process   string     `json:"process"`
	Backup    string     `json:"backup"`
	CheckedAt *time.Time `json:"checked_at"`
}

// serverLastUpgradeResponse 是最近一次在线升级任务（serverSchema.last_upgrade）。
type serverLastUpgradeResponse struct {
	Status        string    `json:"status"`
	TargetVersion string    `json:"target_version"`
	ReasonCode    *string   `json:"reason_code"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// serverResponse 是一台服务器（serverSchema）。
// 资源指标取最新一个指标点，没有点时为 null。
type serverResponse struct {
	ID                   uuid.UUID                   `json:"id"`
	Name                 string                      `json:"name"`
	Status               string                      `json:"status"`
	StatusReason         *string                     `json:"status_reason"`
	RowVersion           int64                       `json:"row_version"`
	RegionCode           *string                     `json:"region_code"` // 地区的两位代码，认不出为 null
	City                 string                      `json:"city"`        // 城市，没有为空串
	Hostname             *string                     `json:"hostname"`
	DDNSHost             *string                     `json:"ddns_host"`
	PublicIPv4           *string                     `json:"public_ipv4"`
	PublicIPv6           *string                     `json:"public_ipv6"`
	PrivateIPv4          *string                     `json:"private_ipv4"`
	Architecture         *string                     `json:"architecture"`
	OSName               *string                     `json:"os_name"`
	AgentVersion         *string                     `json:"agent_version"`
	LastHeartbeatAt      *time.Time                  `json:"last_heartbeat_at"`
	HeartbeatOnline      bool                        `json:"heartbeat_online"`
	Transport            string                      `json:"transport"`             // 在途会话走的通道 grpc / websocket / https；没有在途会话为空
	ConfiguredTransports []string                    `json:"configured_transports"` // 在线节点自报已配置的通道；旧节点或离线为空
	Enrolled             bool                        `json:"enrolled"`
	CPUCores             *int                        `json:"cpu_cores"`
	MemoryMB             *int                        `json:"memory_mb"`
	DiskGB               *int                        `json:"disk_gb"`
	CapacityNodes        int                         `json:"capacity_nodes"`
	Notes                *string                     `json:"notes"`
	NodeCount            int                         `json:"node_count"`
	ActiveNodeCount      int                         `json:"active_node_count"`
	ServingNodeCount     int                         `json:"serving_node_count"`
	NeverSeenNodeCount   int                         `json:"never_seen_node_count"`
	CreatedAt            time.Time                   `json:"created_at"`
	UpdatedAt            time.Time                   `json:"updated_at"`
	CPUBP                *int                        `json:"cpu_bp"`
	MemUsedMB            *int64                      `json:"mem_used_mb"`
	MemTotalMB           *int64                      `json:"mem_total_mb"`
	DiskUsedGB           *int64                      `json:"disk_used_gb"`
	DiskTotalGB          *int64                      `json:"disk_total_gb"`
	MetricsAt            *time.Time                  `json:"metrics_at"`
	BinarySHA256         *string                     `json:"binary_sha256"`
	Upgrade              serverUpgradeOptionResponse `json:"upgrade"`
	LastUpgrade          *serverLastUpgradeResponse  `json:"last_upgrade"`
}

type serversResponse struct {
	Servers []serverResponse `json:"servers"`
	Total   int              `json:"total"`
}

type serverDeletedResponse struct {
	OK bool      `json:"ok"`
	ID uuid.UUID `json:"id"`
}

type serverCutoverResponse struct {
	OK               bool      `json:"ok"`
	ServerID         uuid.UUID `json:"server_id"`
	TargetInstanceID uuid.UUID `json:"target_instance_id"`
	Updated          int       `json:"updated"`
	// RevokedInstanceIDs 是这次一并吊销了身份的机器，没有为 []
	RevokedInstanceIDs []uuid.UUID `json:"revoked_instance_ids"`
}

// serverFrom 把 service 的服务器转成响应。
func serverFrom(s service.Server) serverResponse {
	var last *serverLastUpgradeResponse
	if s.LastUpgrade != nil {
		last = &serverLastUpgradeResponse{
			Status:        s.LastUpgrade.Status,
			TargetVersion: s.LastUpgrade.TargetVersion,
			ReasonCode:    s.LastUpgrade.ReasonCode,
			UpdatedAt:     s.LastUpgrade.UpdatedAt,
		}
	}
	return serverResponse{
		ID:                   s.ID,
		Name:                 s.Name,
		Status:               s.Status,
		StatusReason:         s.StatusReason,
		RowVersion:           s.RowVersion,
		RegionCode:           s.RegionCode,
		City:                 s.City,
		Hostname:             s.Hostname,
		DDNSHost:             s.DDNSHost,
		PublicIPv4:           s.PublicIPv4,
		PublicIPv6:           s.PublicIPv6,
		PrivateIPv4:          s.PrivateIPv4,
		Architecture:         s.Architecture,
		OSName:               s.OSName,
		AgentVersion:         s.AgentVersion,
		LastHeartbeatAt:      s.LastHeartbeatAt,
		HeartbeatOnline:      s.HeartbeatOnline,
		Transport:            s.Transport,
		ConfiguredTransports: append([]string{}, s.ConfiguredTransports...),
		Enrolled:             s.Enrolled,
		CPUCores:             s.CPUCores,
		MemoryMB:             s.MemoryMB,
		DiskGB:               s.DiskGB,
		CapacityNodes:        s.CapacityNodes,
		Notes:                s.Notes,
		NodeCount:            s.NodeCount,
		ActiveNodeCount:      s.ActiveNodeCount,
		ServingNodeCount:     s.ServingNodeCount,
		NeverSeenNodeCount:   s.NeverSeenNodeCount,
		CreatedAt:            s.CreatedAt,
		UpdatedAt:            s.UpdatedAt,
		CPUBP:                s.CPUBp,
		MemUsedMB:            s.MemUsedMB,
		MemTotalMB:           s.MemTotalMB,
		DiskUsedGB:           s.DiskUsedGB,
		DiskTotalGB:          s.DiskTotalGB,
		MetricsAt:            s.MetricsAt,
		BinarySHA256:         s.BinarySHA256,
		Upgrade: serverUpgradeOptionResponse{
			Available:     s.Upgrade.Available,
			AutoDeferred:  s.Upgrade.AutoDeferred,
			TargetVersion: optString(s.Upgrade.TargetVersion),
			Reason:        optString(s.Upgrade.Reason),
		},
		LastUpgrade: last,
	}
}

// optString 把空串转成 nil，便于 JSON 输出 null。
func optString(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// serversFrom 把服务器列表转成响应（切片非 nil）。
func serversFrom(list []service.Server) serversResponse {
	out := make([]serverResponse, 0, len(list))
	for _, s := range list {
		out = append(out, serverFrom(s))
	}
	return serversResponse{Servers: out, Total: len(out)}
}
