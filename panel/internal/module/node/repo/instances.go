// 服务器下的机器（实例，server_instances）：同一个服务器可以有多台真实机器用同一份配置同时接入。
// 主实例的 id 等于服务器 id（存量服务器与「重新接入」都用它）；「加机器」接入时新建一个实例。
package repo

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
)

// EnsureMainInstance 保证这台服务器的主实例存在（id = 服务器 id）；已有就不动。调用方已锁住服务器行。
// viaProxy 为真表示 remoteIP 可能是 CDN 边缘（WebSocket 接入）。
func (r *Repo) EnsureMainInstance(ctx context.Context, serverID uuid.UUID, remoteIP string, viaProxy bool, at time.Time) error {
	return r.d.Conn(ctx).Exec(
		`INSERT INTO server_instances (id, server_id, remote_ip, remote_via_proxy, created_at)
		 VALUES (?, ?, CAST(NULLIF(?::text, '') AS inet), ?, ?) ON CONFLICT (id) DO NOTHING`,
		serverID, serverID, remoteIP, viaProxy, at,
	).Error
}

// InsertInstance 为「加机器」新建一个实例，返回它的 id。调用方已锁住服务器行。viaProxy 同 EnsureMainInstance。
func (r *Repo) InsertInstance(ctx context.Context, serverID uuid.UUID, remoteIP string, viaProxy bool, at time.Time) (uuid.UUID, error) {
	var rows []identityIDRow
	err := r.d.Conn(ctx).Raw(
		`INSERT INTO server_instances (server_id, remote_ip, remote_via_proxy, created_at)
		 VALUES (?, CAST(NULLIF(?::text, '') AS inet), ?, ?) RETURNING id`, serverID, remoteIP, viaProxy, at,
	).Scan(&rows).Error
	if err != nil || len(rows) == 0 {
		return uuid.Nil, err
	}
	return rows[0].ID, nil
}

// UpdateInstanceAgent 写这台机器的自报信息（Hello / 接入时）；与库里相同时不写。
func (r *Repo) UpdateInstanceAgent(ctx context.Context, instanceID uuid.UUID, in ServerAgentInfo) error {
	return r.d.Conn(ctx).Exec(`UPDATE server_instances SET
  agent_version = ?, binary_sha256 = ?, hostname = ?, os_name = ?, architecture = ?
WHERE id = ?
  AND ROW(agent_version, binary_sha256, hostname, os_name, architecture)
      IS DISTINCT FROM ROW(CAST(? AS text), CAST(? AS text), CAST(? AS text), CAST(? AS text), CAST(? AS text))`,
		in.AgentVersion, in.BinarySHA256, in.Hostname, in.OSName, in.Architecture, instanceID,
		in.AgentVersion, in.BinarySHA256, in.Hostname, in.OSName, in.Architecture,
	).Error
}

// TouchInstanceHeartbeat 写这台机器的最后心跳时间；库里的值不早于 staleBefore 时不写（读路径上的写，没必要每拍写）。
func (r *Repo) TouchInstanceHeartbeat(ctx context.Context, instanceID uuid.UUID, at, staleBefore time.Time) error {
	return r.d.Conn(ctx).Exec(`UPDATE server_instances SET last_heartbeat_at = ?
WHERE id = ? AND (last_heartbeat_at IS NULL OR last_heartbeat_at <= ?)`, at, instanceID, staleBefore).Error
}

// InstanceRow 是后台机器列表的一行：实例本身加它当前有效身份的状态。
type InstanceRow struct {
	model.ServerInstance
	// IdentityStatus 是该机器最近一份身份的状态：active、pending（续期中）、revoked、superseded；没有为空
	IdentityStatus *string    `gorm:"column:identity_status"`
	IdentityExpiry *time.Time `gorm:"column:identity_expires_at"`
}

// ListInstances 列出这台服务器的机器（最早接入的在前）。每台带最近一份身份的状态。
func (r *Repo) ListInstances(ctx context.Context, serverID uuid.UUID) ([]InstanceRow, error) {
	var rows []InstanceRow
	err := r.d.Conn(ctx).Raw(
		`SELECT si.*, li.status AS identity_status, li.expires_at AS identity_expires_at
		   FROM server_instances si
		   LEFT JOIN LATERAL (
		     SELECT i.status, i.expires_at FROM server_identities i
		      WHERE i.instance_id = si.id AND i.activated_at IS NOT NULL
		      ORDER BY (i.status = 'active') DESC, i.activated_at DESC LIMIT 1
		   ) li ON true
		  WHERE si.server_id = ?
		  ORDER BY si.created_at, si.id`, serverID,
	).Scan(&rows).Error
	return rows, err
}

// InstanceServerID 取实例所属服务器；没有这个实例返回 nil, nil。
func (r *Repo) InstanceServerID(ctx context.Context, instanceID uuid.UUID) (*uuid.UUID, error) {
	var rows []struct {
		ServerID uuid.UUID `gorm:"column:server_id"`
	}
	if err := r.d.Conn(ctx).Raw(`SELECT server_id FROM server_instances WHERE id = ?`, instanceID).Scan(&rows).Error; err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0].ServerID, nil
}

// RolloutInstanceRow 是节点端收敛（fleet）要的一台在役机器的事实。
type RolloutInstanceRow struct {
	ServerID   uuid.UUID `gorm:"column:server_id"`
	InstanceID uuid.UUID `gorm:"column:instance_id"`
	ServerName string    `gorm:"column:server_name"`
	// ServerStatus 是服务器的状态（是否就绪由 service 判）
	ServerStatus    string     `gorm:"column:server_status"`
	LastHeartbeatAt *time.Time `gorm:"column:last_heartbeat_at"`
	// FailedNodes 是服务器名下启用的节点里因程序原因没起来的个数
	FailedNodes int `gorm:"column:failed_nodes"`
}

// RolloutInstances 列出每台未删除服务器下每台在役机器（已下线的口径同 RetiredInstances），按服务器 id、机器 id。
// 「因程序原因没起来」：未删除、启用、runtime_status 是 degraded 或 down、runtime_reason 以 not_started 或 config_apply_failed 开头。
func (r *Repo) RolloutInstances(ctx context.Context) ([]RolloutInstanceRow, error) {
	var rows []RolloutInstanceRow
	err := r.d.Conn(ctx).Raw(
		`SELECT s.id AS server_id, si.id AS instance_id, s.name AS server_name, s.status AS server_status,
		        si.last_heartbeat_at, COALESCE(f.failed_nodes, 0) AS failed_nodes
		   FROM servers s
		   JOIN server_instances si ON si.server_id = s.id
		   LEFT JOIN (
		     SELECT n.server_id, count(*) AS failed_nodes FROM nodes n
		      WHERE n.deleted_at IS NULL AND n.serving_status = 'active'
		        AND n.runtime_status IN ('degraded', 'down')
		        AND (starts_with(n.runtime_reason, 'not_started') OR starts_with(n.runtime_reason, 'config_apply_failed'))
		      GROUP BY n.server_id
		   ) f ON f.server_id = s.id
		  WHERE s.deleted_at IS NULL
		    AND NOT (EXISTS (SELECT 1 FROM server_identities i WHERE i.instance_id = si.id AND i.status = 'revoked')
		             AND NOT EXISTS (SELECT 1 FROM server_identities i WHERE i.instance_id = si.id AND i.status IN ('active', 'pending')))
		  ORDER BY s.id, si.id`,
	).Scan(&rows).Error
	return rows, err
}
