package repo

// 节点的读写与写库错误的翻译。

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

var (
	// ErrNodeNameTaken 表示节点名称已被未删除的节点占用（nodes_name_live_key）。
	ErrNodeNameTaken = errors.New("node: 节点名称已存在")
	// ErrListenClaimTaken 表示同一服务器上未退役的节点已占用这个端口上冲突的 L4（nodes_listen_tcp_claim_key / nodes_listen_udp_claim_key）。
	ErrListenClaimTaken = errors.New("node: 同机端口已被占用")
	// ErrServerNameTaken 表示服务器名称已被未删除的服务器占用（servers_name_live_key）。
	ErrServerNameTaken = errors.New("node: 服务器名称已存在")
	// ErrInventoryCheck 表示写入不满足 CHECK 约束（23514）。
	ErrInventoryCheck = errors.New("node: 数据不满足库约束")
)

// inventoryErrs 把写服务器、节点时的约束错误译成本包哨兵：端口门禁的唯一索引与重名按约束名分开报，其余唯一冲突当节点重名。
var inventoryErrs = db.ConstraintErrors{
	ByCode: map[string]error{db.CodeUnique: ErrNodeNameTaken, db.CodeCheck: ErrInventoryCheck},
	ByName: map[string]error{
		"nodes_listen_tcp_claim_key": ErrListenClaimTaken,
		"nodes_listen_udp_claim_key": ErrListenClaimTaken,
		"servers_name_live_key":      ErrServerNameTaken,
	},
}

// inventoryErr 把写服务器、节点时的约束错误译成本包哨兵。
func inventoryErr(err error) error { return inventoryErrs.Map(err) }

// nodeColumns 是读 nodes 一行的列清单（别名 n）；jsonb 以文本取出。
// nodePoolIDsCol 取节点所属权限组的 id 列表（JSON 数组文本，按 id 升序，经 gorm 的 json 序列化读成 []uuid.UUID）。
const nodePoolIDsCol = `(SELECT coalesce(jsonb_agg(m.pool_id ORDER BY m.pool_id), '[]'::jsonb) FROM node_pool_members m WHERE m.node_id = n.id)::text AS pool_ids`

const nodeColumns = `n.id, n.node_no, n.server_id, n.allow_standalone_sale, n.relay_only, ` + nodePoolIDsCol + `, n.name, n.display_name, n.country_code,
 n.serving_status, n.node_type, n.server_host, n.server_port, n.listen_l4,
 n.protocol_config::text AS protocol_config, n.protocol_schema_version, n.config_validated_at,
 n.traffic_rate, n.sort_order, n.row_version,
 n.tags::text AS tags, n.traffic_limit_bytes, n.traffic_reset_day, n.traffic_used_bytes, n.traffic_reset_at,
 n.traffic_exceeded_at, n.traffic_rate_schedule::text AS traffic_rate_schedule, n.speed_limit_kbps,
 n.runtime_status, n.runtime_reason, n.runtime_reason_node_id, n.runtime_state_at,
 n.applied_config_sha256, n.applied_config_at,
 n.apply_failed_sha256, n.apply_failed_reason, n.apply_failed_detail, n.apply_failed_at,
 n.retired_at, n.deleted_at, n.created_at, n.updated_at`

// forUpdateSuffix 返回读一行时追加的锁子句。
func forUpdateSuffix(forUpdate bool) string {
	if forUpdate {
		return " FOR UPDATE"
	}
	return ""
}

// NodeByID 读一个未删除的节点；forUpdate 时加行锁。
func (r *Repo) NodeByID(ctx context.Context, id uuid.UUID, forUpdate bool) (model.Node, bool, error) {
	var n model.Node
	err := r.d.Conn(ctx).Raw(
		"SELECT "+nodeColumns+" FROM nodes n WHERE n.id = ? AND n.deleted_at IS NULL"+forUpdateSuffix(forUpdate), id,
	).Scan(&n).Error
	if err != nil {
		return model.Node{}, false, err
	}
	if n.ID == uuid.Nil {
		return model.Node{}, false, nil
	}
	return n, true, nil
}

// LockNodeNoKey 读一个未删除的节点并加 FOR NO KEY UPDATE（删节点用）：挡住同时改它的写，但不挡授权、商品等外键插入
// 要的 KEY SHARE。删节点要等结算放开商品行，而节点购买结算拿着商品共享锁再插授权（外键要节点行 KEY SHARE），
// 这里拿 FOR UPDATE 就会与它互等（40P01，PR #79 审查应改 1）；软删只改 deleted_at 等非键列，NO KEY 就够。
func (r *Repo) LockNodeNoKey(ctx context.Context, id uuid.UUID) (model.Node, bool, error) {
	var n model.Node
	err := r.d.Conn(ctx).Raw(
		"SELECT "+nodeColumns+" FROM nodes n WHERE n.id = ? AND n.deleted_at IS NULL FOR NO KEY UPDATE", id,
	).Scan(&n).Error
	if err != nil {
		return model.Node{}, false, err
	}
	return n, n.ID != uuid.Nil, nil
}

// LockServerLiveNodes 按 id 升序给服务器名下没删除、没退役的节点加 FOR NO KEY UPDATE（删服务器用，范围同 ServerLiveNodes），
// 返回锁住的 id。锁序节点 → 服务器（同 PatchNode、BindNode、换机），调用方锁完再锁服务器行；NO KEY 的理由同 LockNodeNoKey。
func (r *Repo) LockServerLiveNodes(ctx context.Context, serverID uuid.UUID) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := r.d.Conn(ctx).Raw(`
		SELECT id FROM nodes
		 WHERE server_id = ? AND deleted_at IS NULL AND serving_status IN ('draft', 'active', 'disabled')
		 ORDER BY id FOR NO KEY UPDATE`, serverID).Scan(&out).Error
	return out, err
}

// NodeNameTaken 报告这个名字是否已被未删除的节点占用（与 nodes_name_live_key 同口径：区分大小写、不含已删除的）。
func (r *Repo) NodeNameTaken(ctx context.Context, name string) (bool, error) {
	var taken bool
	err := r.d.Conn(ctx).Raw(
		"SELECT EXISTS (SELECT 1 FROM nodes WHERE name = ? AND deleted_at IS NULL)", name,
	).Scan(&taken).Error
	return taken, err
}

// NodeCountry 是一个在用节点的国家代码与名字（官网首页按地区数节点用）。
type NodeCountry struct {
	CountryCode *string `gorm:"column:country_code"`
	Name        string  `gorm:"column:name"`
}

// ActiveNodeCountries 列出全部在用（serving_status = 'active'、未删除）节点的国家代码与名字。
func (r *Repo) ActiveNodeCountries(ctx context.Context) ([]NodeCountry, error) {
	var out []NodeCountry
	err := r.d.Conn(ctx).Raw(
		"SELECT n.country_code, n.name FROM nodes n WHERE n.serving_status = 'active' AND n.deleted_at IS NULL",
	).Scan(&out).Error
	return out, err
}

// NodesByIDsForUpdate 按 id 顺序锁住一批未删除的节点（批量改状态、排序用）；缺失的不在结果里。
func (r *Repo) NodesByIDsForUpdate(ctx context.Context, ids []uuid.UUID) ([]model.Node, error) {
	if len(ids) == 0 {
		return []model.Node{}, nil
	}
	var out []model.Node
	err := r.d.Conn(ctx).Raw(
		"SELECT "+nodeColumns+" FROM nodes n WHERE n.deleted_at IS NULL AND n.id IN ? ORDER BY n.id FOR UPDATE", ids,
	).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.Node{}
	}
	return out, nil
}

// nodeInserted 是 INSERT ... RETURNING 回填的列。
type nodeInserted struct {
	ID        uuid.UUID `gorm:"column:id"`
	NodeNo    int64     `gorm:"column:node_no"`
	CreatedAt time.Time `gorm:"column:created_at"`
	UpdatedAt time.Time `gorm:"column:updated_at"`
	// TrafficResetAt 是库里 now() 写的用量起算时刻
	TrafficResetAt time.Time `gorm:"column:traffic_reset_at"`
}

// jsonArrayText 把 jsonb 数组列的文本缺省成 "[]"（model 里空串表示没填）。
func jsonArrayText(s string) string {
	if s == "" {
		return "[]"
	}
	return s
}

// InsertNode 插入一个节点，回填 ID、NodeNo、CreatedAt、UpdatedAt。
func (r *Repo) InsertNode(ctx context.Context, n *model.Node) error {
	var got nodeInserted
	err := r.d.Conn(ctx).Raw(`INSERT INTO nodes
		(server_id, allow_standalone_sale, relay_only, name, display_name, country_code, serving_status, node_type, server_host,
		 server_port, listen_l4, protocol_config, protocol_schema_version, config_validated_at,
		 traffic_rate, sort_order, tags, traffic_limit_bytes, traffic_reset_day, traffic_rate_schedule, speed_limit_kbps)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CAST(? AS jsonb), ?, ?, ?, ?, CAST(? AS jsonb), ?, ?, CAST(? AS jsonb), ?)
		RETURNING id, node_no, created_at, updated_at, traffic_reset_at`,
		n.ServerID, n.AllowStandaloneSale, n.RelayOnly, n.Name, n.DisplayName, n.CountryCode, n.ServingStatus, n.NodeType, n.ServerHost,
		n.ServerPort, n.ListenL4, n.ProtocolConfig, n.ProtocolSchemaVersion, n.ConfigValidatedAt,
		n.TrafficRate, n.SortOrder, jsonArrayText(n.Tags), n.TrafficLimitBytes, n.TrafficResetDay, jsonArrayText(n.TrafficRateSchedule),
		n.SpeedLimitKbps,
	).Scan(&got).Error
	if err != nil {
		return inventoryErr(err)
	}
	n.ID, n.NodeNo, n.CreatedAt, n.UpdatedAt = got.ID, got.NodeNo, got.CreatedAt, got.UpdatedAt
	n.TrafficResetAt = got.TrafficResetAt
	n.RowVersion = 1
	return nil
}

// UpdateNodeSpec 整体改写节点的可编辑列并把 row_version 加一；只改 row_version = expected 的未删除行。
// traffic_exceeded_at 由调用方按已锁住的行算好（有上限且已用 >= 上限时非空，否则为空，库里 nodes_traffic_exceeded_shape 兜底）；
// traffic_used_bytes 不在这里改（流量入账与重置各有专门的写）；traffic_reset_at 只会被推后：写 GREATEST(原值, n.TrafficResetAt)，
// 设或改重置日时调用方传本周期起点，其余情况传读出的原值（或零值），都不会把它往前拨。
func (r *Repo) UpdateNodeSpec(ctx context.Context, id uuid.UUID, expected int64, n *model.Node) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE nodes SET
		name = ?, display_name = ?, country_code = ?, allow_standalone_sale = ?, relay_only = ?, node_type = ?, server_host = ?,
		server_port = ?, listen_l4 = ?, protocol_config = CAST(? AS jsonb),
		protocol_schema_version = ?, config_validated_at = ?, traffic_rate = ?,
		tags = CAST(? AS jsonb), traffic_limit_bytes = ?, traffic_reset_day = ?, traffic_exceeded_at = ?,
		traffic_rate_schedule = CAST(? AS jsonb), traffic_reset_at = GREATEST(traffic_reset_at, ?), speed_limit_kbps = ?,
		row_version = row_version + 1, updated_at = now()
		WHERE id = ? AND row_version = ? AND deleted_at IS NULL`,
		n.Name, n.DisplayName, n.CountryCode, n.AllowStandaloneSale, n.RelayOnly, n.NodeType, n.ServerHost,
		n.ServerPort, n.ListenL4, n.ProtocolConfig,
		n.ProtocolSchemaVersion, n.ConfigValidatedAt, n.TrafficRate,
		jsonArrayText(n.Tags), n.TrafficLimitBytes, n.TrafficResetDay, n.TrafficExceededAt,
		jsonArrayText(n.TrafficRateSchedule), n.TrafficResetAt, n.SpeedLimitKbps,
		id, expected,
	)
	if res.Error != nil {
		return false, inventoryErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// realityClearSQL 清空 REALITY 目标站自测结果（00124 的七列），换服务器时与运行状态一起清。
const realityClearSQL = `reality_checked_at = NULL, reality_error_code = NULL, reality_tls13 = NULL, reality_hybrid_ok = NULL,
		reality_group = NULL, reality_h2 = NULL, reality_handshake_ms = NULL`

// SetNodeServer 改节点所在服务器（serverID 为 nil 即解绑）与端口、L4：port 与 l4 同空同有（nodes_listen_shape）。
// 上一台服务器报的运行状态与配置回执随之清空，免得新服务器上报之前把旧的当成新的。
func (r *Repo) SetNodeServer(ctx context.Context, id uuid.UUID, expected int64, serverID *uuid.UUID, port *int, l4 *string) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE nodes SET server_id = ?, server_port = ?, listen_l4 = ?,
		runtime_status = NULL, runtime_reason = NULL, runtime_reason_node_id = NULL, runtime_state_at = NULL,
		cert_identifier = NULL, cert_not_after = NULL, cert_error_code = NULL, cert_error_detail = NULL, cert_next_attempt_at = NULL, cert_state_at = NULL,
		`+realityClearSQL+`,
		applied_config_sha256 = NULL, applied_config_at = NULL,
		apply_failed_sha256 = NULL, apply_failed_reason = NULL, apply_failed_detail = NULL, apply_failed_at = NULL,
		row_version = row_version + 1, updated_at = now()
		WHERE id = ? AND row_version = ? AND deleted_at IS NULL`, serverID, port, l4, id, expected)
	if res.Error != nil {
		return false, inventoryErr(res.Error)
	}
	if res.RowsAffected != 1 {
		return false, nil
	}
	// 每台机器各自报的那份（server_instance_nodes）同样作废
	if err := r.d.Conn(ctx).Exec(`DELETE FROM server_instance_nodes WHERE node_id = ?`, id).Error; err != nil {
		return false, err
	}
	return true, nil
}

// NodeHostCutover 是换机事务里一条已校验的地址更新。
type NodeHostCutover struct {
	ID         uuid.UUID `json:"id"`
	RowVersion int64     `json:"row_version"`
	FromHost   string    `json:"from_host"`
	ToHost     string    `json:"to_host"`
}

// CutoverNodeHosts 一次更新一批节点地址并作废旧机器事实；调用方已按 id 锁住并校验全部节点。
// 返回实际更新行数，少于输入数表示并发事实已变化，调用方必须回滚整笔事务。
func (r *Repo) CutoverNodeHosts(ctx context.Context, items []NodeHostCutover) (int64, error) {
	if len(items) == 0 {
		return 0, nil
	}
	payload, err := json.Marshal(items)
	if err != nil {
		return 0, err
	}
	res := r.d.Conn(ctx).Exec(`UPDATE nodes AS n SET
		server_host = x.to_host,
		runtime_status = NULL, runtime_reason = NULL, runtime_reason_node_id = NULL, runtime_state_at = NULL,
		cert_identifier = NULL, cert_not_after = NULL, cert_error_code = NULL, cert_error_detail = NULL, cert_next_attempt_at = NULL, cert_state_at = NULL,
		`+realityClearSQL+`,
		applied_config_sha256 = NULL, applied_config_at = NULL,
		apply_failed_sha256 = NULL, apply_failed_reason = NULL, apply_failed_detail = NULL, apply_failed_at = NULL,
		row_version = n.row_version + 1, updated_at = now()
	FROM jsonb_to_recordset(?::jsonb) AS x(id uuid, row_version bigint, from_host text, to_host text)
	WHERE n.id = x.id AND n.row_version = x.row_version AND n.server_host = x.from_host AND n.deleted_at IS NULL`, string(payload))
	if res.Error != nil {
		return 0, inventoryErr(res.Error)
	}
	if res.RowsAffected != int64(len(items)) {
		return res.RowsAffected, nil
	}
	ids := make([]uuid.UUID, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	if err := r.d.Conn(ctx).Exec(`DELETE FROM server_instance_nodes WHERE node_id IN ?`, ids).Error; err != nil {
		return 0, err
	}
	return res.RowsAffected, nil
}

// SetNodeSortOrder 改节点的排序键。
func (r *Repo) SetNodeSortOrder(ctx context.Context, id uuid.UUID, expected int64, sortOrder int) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE nodes SET sort_order = ?, row_version = row_version + 1, updated_at = now()
		WHERE id = ? AND row_version = ? AND deleted_at IS NULL`, sortOrder, id, expected)
	if res.Error != nil {
		return false, res.Error
	}
	return res.RowsAffected == 1, nil
}

// SetNodeServing 改服务状态：只改 serving_status = from 且 row_version = expected 的行，0 行即并发冲突。
// 转 retired 时记 retired_at（库里 nodes_retired_shape 要求两者一致），并清掉运行状态（nodes_retired_runtime_shape：
// 退役节点不再运行，上一拍报的「运行中」不算数）。
func (r *Repo) SetNodeServing(ctx context.Context, id uuid.UUID, from string, expected int64, to string) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE nodes SET serving_status = @to,
		retired_at = CASE WHEN @to = 'retired' THEN now() ELSE NULL END,
		runtime_status = CASE WHEN @to = 'retired' THEN NULL ELSE runtime_status END,
		runtime_reason = CASE WHEN @to = 'retired' THEN NULL ELSE runtime_reason END,
		runtime_reason_node_id = CASE WHEN @to = 'retired' THEN NULL ELSE runtime_reason_node_id END,
		runtime_state_at = CASE WHEN @to = 'retired' THEN NULL ELSE runtime_state_at END,
		row_version = row_version + 1, updated_at = now()
		WHERE id = @id AND serving_status = @from AND row_version = @expected AND deleted_at IS NULL`,
		map[string]any{"to": to, "id": id, "from": from, "expected": expected})
	if res.Error != nil {
		return false, inventoryErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// SoftDeleteNode 软删一个已退役的节点（nodes_deleted_shape 要求删掉的必须是 retired）。
func (r *Repo) SoftDeleteNode(ctx context.Context, id uuid.UUID, expected int64) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE nodes SET deleted_at = now(), row_version = row_version + 1, updated_at = now()
		WHERE id = ? AND row_version = ? AND deleted_at IS NULL AND serving_status = 'retired'`, id, expected)
	if res.Error != nil {
		return false, inventoryErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// nodeNameRow 是只取名字的一行。
type nodeNameRow struct {
	Name string `gorm:"column:name"`
}

// NodePortHolder 返回同服务器同端口上 L4 落在 l4s 里（调用方传与新节点冲突的全部取值）的未退役节点的名字；exclude 非 nil 时排除它自己。
func (r *Repo) NodePortHolder(ctx context.Context, serverID uuid.UUID, port int, l4s []string, exclude *uuid.UUID) (string, bool, error) {
	if len(l4s) == 0 {
		return "", false, nil
	}
	q := `SELECT n.name FROM nodes n
		WHERE n.server_id = ? AND n.server_port = ? AND n.listen_l4 IN ?
		  AND n.serving_status <> 'retired' AND n.deleted_at IS NULL`
	args := []any{serverID, port, l4s}
	if exclude != nil {
		q += " AND n.id <> ?"
		args = append(args, *exclude)
	}
	q += " ORDER BY n.created_at, n.id LIMIT 1"
	var rows []nodeNameRow
	if err := r.d.Conn(ctx).Raw(q, args...).Scan(&rows).Error; err != nil {
		return "", false, err
	}
	if len(rows) == 0 {
		return "", false, nil
	}
	return rows[0].Name, true, nil
}

// NodeUDPPortClaim 是同机端口门禁里查跳跃端口用的一行：别的未退役节点的主端口、L4 与协议配置。
type NodeUDPPortClaim struct {
	Name           string `gorm:"column:name"`
	NodeType       string `gorm:"column:node_type"`
	Port           int    `gorm:"column:port"`
	L4             string `gorm:"column:l4"`
	ProtocolConfig string `gorm:"column:protocol_config"`
}

// NodeUDPPortClaims 取同服务器上听 UDP（udp 或 tcp+udp）的未退役节点里，主端口落在 ports 里、或配了 hysteria2 跳跃端口的那些；exclude 非 nil 时排除它自己。
// 只走 server_id 一个条件定位（一台服务器上的节点不多），跳跃端口的解析与比较在 service。
func (r *Repo) NodeUDPPortClaims(ctx context.Context, serverID uuid.UUID, ports []int, exclude *uuid.UUID) ([]NodeUDPPortClaim, error) {
	portCond := "false"
	args := []any{serverID, []string{"udp", "tcp+udp"}}
	if len(ports) > 0 {
		portCond = "n.server_port IN ?"
		args = append(args, ports)
	}
	q := `SELECT n.name, n.node_type, n.server_port AS port, n.listen_l4 AS l4, n.protocol_config::text AS protocol_config
		FROM nodes n
		WHERE n.server_id = ? AND n.listen_l4 IN ?
		  AND n.serving_status <> 'retired' AND n.deleted_at IS NULL
		  AND (` + portCond + ` OR (n.node_type = 'hysteria2' AND coalesce(n.protocol_config->>'hop_ports', '') <> ''))`
	if exclude != nil {
		q += " AND n.id <> ?"
		args = append(args, *exclude)
	}
	q += " ORDER BY n.created_at, n.id"
	var rows []NodeUDPPortClaim
	if err := r.d.Conn(ctx).Raw(q, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// nodeCountRow 是只取计数的一行。
type nodeCountRow struct {
	N int `gorm:"column:n"`
}

// CountLiveNodesOnServer 数服务器上未退役、未删除的节点（容量门槛）。
func (r *Repo) CountLiveNodesOnServer(ctx context.Context, serverID uuid.UUID) (int, error) {
	var c nodeCountRow
	err := r.d.Conn(ctx).Raw(`SELECT count(*)::int AS n FROM nodes
		WHERE server_id = ? AND deleted_at IS NULL AND serving_status <> 'retired'`, serverID).Scan(&c).Error
	return c.N, err
}

// SetNodePools 把节点的权限组整体换成 poolIDs（先清后写，调用方在事务里、已锁住节点与这些池）；空列表即不属于任何组。
func (r *Repo) SetNodePools(ctx context.Context, nodeID uuid.UUID, poolIDs []uuid.UUID) error {
	tx := r.d.Conn(ctx)
	if err := tx.Exec("DELETE FROM node_pool_members WHERE node_id = ?", nodeID).Error; err != nil {
		return err
	}
	for _, id := range poolIDs {
		if err := tx.Exec("INSERT INTO node_pool_members (node_id, pool_id) VALUES (?, ?)", nodeID, id).Error; err != nil {
			return inventoryErr(err)
		}
	}
	return nil
}
