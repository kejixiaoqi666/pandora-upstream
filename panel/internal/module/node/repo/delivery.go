package repo

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
)

// NodeDegradedCond 是「节点报告它的入站没按期望在服务」的唯一口径（别名 n），恒为 true / false：
// 运行状态是 degraded（新配置没装上，旧配置还在服务）或 down（入站没在服务），或最近一次应用配置失败
// （apply_failed_*，成功应用更新的版本后清空）。降级节点不排除、只在线路分层里排到后面（service.preferFresh）。
const NodeDegradedCond = `(coalesce(n.runtime_status IN ('degraded', 'down'), false) OR n.apply_failed_sha256 IS NOT NULL)`

// DeliveryRelay 是一条已启用的中转线路定义。
type DeliveryRelay struct {
	Name       string  `json:"name"`
	Host       string  `json:"host"`
	Port       int     `json:"port"`
	SNI        *string `json:"sni"`
	HostHeader *string `json:"host_header"`
}

// DeliveryChainMember 是入口链式组里一个已启用的落地成员（订阅里一个成员一条线路）。
type DeliveryChainMember struct {
	Code int `json:"code"`
	// Name 已按「成员名，空则落地节点名」取好
	Name        string          `json:"name"`
	CountryCode string          `json:"country_code"`
	Factor      decimal.Decimal `json:"factor"`
}

// DeliveryChain 是入口节点的链式组（组与成员都启用才有）。
type DeliveryChain struct {
	GroupID uuid.UUID             `json:"group_id"`
	Members []DeliveryChainMember `json:"members"`
}

// DeliveryNodeRow 是一条候选线路：池里满足 DeliverableNodeCond 的节点。
type DeliveryNodeRow struct {
	// Chain 非空表示这个节点是入口且组内有启用成员：订阅只出成员线路
	Chain *DeliveryChain
	ID    uuid.UUID
	// ServerID 是节点所在服务器（投放按它查节点端能力，如端口跳跃）
	ServerID uuid.UUID
	// RealitySIDMark 不来自库：service 按节点端能力填（服务器全部在线实例认专属 short_id 时为真）
	RealitySIDMark bool
	// Name 是 display_name，空则用 name
	Name     string
	NodeType string
	Host     string
	Port     int
	// ProtocolConfig 是库里的存储形状（JSON 对象文本）
	ProtocolConfig string
	TrafficRate    decimal.Decimal
	// RateSchedule 是时段倍率（jsonb 数组文本）
	RateSchedule string
	// ECHConfigList 是当前有效 ECH 钥的公开配置列表字节（nil 表示未开）
	ECHConfigList []byte
	// SelfCertFingerprint 是自签证书的指纹（小写 hex）；没有自签证书为空
	SelfCertFingerprint string
	// Relays 是已启用的中转列表
	Relays []DeliveryRelay
	// RelayOnly 为真且 Relays 非空时，订阅只出中转线，不出节点自己的线
	RelayOnly bool
	// HeartbeatFresh 是服务器心跳不早于 freshSince
	HeartbeatFresh bool
	// Degraded 按 NodeDegradedCond
	Degraded bool
	// Tags 是节点标签（只用于订阅 filter 参数的精确匹配，不出现在订阅内容里）
	Tags []string
	// CountryCode 是节点落地的国家代码（后台属性；空串表示未标注）。只给渲染器判断是否香港出口用，不出现在订阅内容里
	CountryCode string
	// PoolGroupIDs 是这次取线路所用的那些池（节点所属池 ∩ 取线路的池）的「仅限用户组」并集；
	// 其中只要有一个池不限定组就不限定（空 = 不限定）
	PoolGroupIDs []uuid.UUID
}

type deliveryNodeScan struct {
	ID             uuid.UUID       `gorm:"column:id"`
	ServerID       uuid.UUID       `gorm:"column:server_id"`
	Name           string          `gorm:"column:name"`
	NodeType       string          `gorm:"column:node_type"`
	Host           string          `gorm:"column:host"`
	Port           int             `gorm:"column:port"`
	ProtocolConfig string          `gorm:"column:protocol_config"`
	TrafficRate    decimal.Decimal `gorm:"column:traffic_rate"`
	RateSchedule   string          `gorm:"column:rate_schedule"`
	ECHConfigList  []byte          `gorm:"column:ech_config_list"`
	SelfCertFP     string          `gorm:"column:self_cert_fp"`
	Relays         string          `gorm:"column:relays"`
	Chain          string          `gorm:"column:chain"`
	RelayOnly      bool            `gorm:"column:relay_only"`
	HeartbeatFresh bool            `gorm:"column:heartbeat_fresh"`
	Degraded       bool            `gorm:"column:degraded"`
	PoolGroupIDs   string          `gorm:"column:pool_group_ids"`
	Tags           string          `gorm:"column:tags"`
	CountryCode    *string         `gorm:"column:country_code"`
}

// DeliveryNodes 一条 SQL 取这些池里能发给用户的节点（DeliverableNodeCond），带分层事实与池的用户组名单，
// 按 sort_order、node_no 排序。节点按 node_pool_members_pool_idx 取（一个节点属于多个所取的池也只出一行），
// 池的名单按 node_pool_user_groups 主键前缀取。
// SQL 中附带：
// 1. rate_schedule：时段倍率（jsonb 文本）
// 2. ech_config_list：走 node_ech_keys_current_key 索引取得的当前有效公开 ECH 配置列表字节
// 3. relays：走 node_relays_parent_idx 索引聚合的已启用中转线路 JSON 数组
func (r *Repo) DeliveryNodes(ctx context.Context, poolIDs []uuid.UUID, freshSince time.Time) ([]DeliveryNodeRow, error) {
	return r.deliveryNodesWhere(ctx, "n.id IN (SELECT pm.node_id FROM node_pool_members pm WHERE pm.pool_id IN ?)", poolIDs, poolIDs, freshSince)
}

// DeliveryNodesByIDs 取这些节点里可下发的（独立节点授权用）：同一条 SQL、同一个可下发条件，只是不看池；
// 返回行里的 PoolGroupIDs 是节点所在池的用户组限定，授权调用方要忽略它。
func (r *Repo) DeliveryNodesByIDs(ctx context.Context, nodeIDs []uuid.UUID, freshSince time.Time) ([]DeliveryNodeRow, error) {
	return r.deliveryNodesWhere(ctx, "n.id IN ?", nodeIDs, nil, freshSince)
}

// deliveryNodesWhere 的 groupPools 是算「仅限用户组」时用的池：节点属于其中几个池就看那几个；为空不算（取空名单）。
func (r *Repo) deliveryNodesWhere(ctx context.Context, cond string, ids, groupPools []uuid.UUID, freshSince time.Time) ([]DeliveryNodeRow, error) {
	if len(ids) == 0 {
		return []DeliveryNodeRow{}, nil
	}
	groupsExpr := `''`
	args := []any{freshSince}
	if len(groupPools) > 0 {
		// 所取的池里只要有一个不限定组，这个节点就对所有组开放（空名单）；都限定时取它们名单的并集
		groupsExpr = `CASE WHEN EXISTS (SELECT 1 FROM node_pool_members gm
		                                WHERE gm.node_id = n.id AND gm.pool_id IN ?
		                                  AND NOT EXISTS (SELECT 1 FROM node_pool_user_groups g0 WHERE g0.pool_id = gm.pool_id))
		              THEN ''
		              ELSE array_to_string(ARRAY(SELECT DISTINCT g.user_group_id::text FROM node_pool_members gm
		                                           JOIN node_pool_user_groups g ON g.pool_id = gm.pool_id
		                                          WHERE gm.node_id = n.id AND gm.pool_id IN ? ORDER BY 1), ',')
		         END`
		args = append(args, groupPools, groupPools)
	}
	args = append(args, ids)
	var rows []deliveryNodeScan
	err := r.d.Conn(ctx).Raw(`
		SELECT n.id, n.server_id,
		       coalesce(nullif(n.display_name, ''), n.name) AS name,
		       n.node_type, n.server_host AS host, n.server_port AS port,
		       n.protocol_config, n.traffic_rate, n.relay_only, n.tags::text AS tags, n.country_code AS country_code,
		       n.traffic_rate_schedule::text AS rate_schedule,
		       (SELECT k.config_list FROM node_ech_keys k WHERE k.node_id = n.id AND k.superseded_at IS NULL) AS ech_config_list,
		       coalesce((SELECT c.fingerprint FROM node_self_certs c WHERE c.node_id = n.id), '') AS self_cert_fp,
		       coalesce((SELECT jsonb_agg(jsonb_build_object('name', r.name, 'host', r.server_host, 'port', r.server_port,
		                                                     'sni', r.sni, 'host_header', r.host_header)
		                                 ORDER BY r.sort_order, r.id)
		                  FROM node_relays r WHERE r.parent_node_id = n.id AND r.enabled), '[]'::jsonb)::text AS relays,
		       (SELECT jsonb_build_object('group_id', g.id, 'members', jsonb_agg(
                               jsonb_build_object('code', cm.code, 'name', coalesce(cm.name, nullif(ln.display_name, ''), ln.name, '#' || cm.code),
                                                  'country_code', ln.country_code, 'factor', cm.traffic_rate_factor) ORDER BY cm.sort_order, cm.code))::text
                      FROM chain_groups g
                      JOIN chain_members cm ON cm.group_id = g.id AND cm.enabled
                      LEFT JOIN nodes ln ON ln.id = cm.landing_node_id AND ln.deleted_at IS NULL AND ln.serving_status <> 'retired'
                     WHERE g.entry_node_id = n.id AND g.enabled AND (ln.id IS NOT NULL OR cm.external_outbound IS NOT NULL)
                     GROUP BY g.id) AS chain,
                   coalesce(s.last_heartbeat_at >= ?, false) AS heartbeat_fresh,
		       `+NodeDegradedCond+` AS degraded,
		       `+groupsExpr+` AS pool_group_ids
		  FROM nodes n
		  JOIN servers s ON s.id = n.server_id
		 WHERE `+cond+` AND `+DeliverableNodeCond+`
		 ORDER BY n.sort_order, n.node_no`, args...).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]DeliveryNodeRow, len(rows))
	for i, row := range rows {
		groups, err := parseUUIDList(row.PoolGroupIDs)
		if err != nil {
			return nil, err
		}
		var tags []string
		if row.Tags != "" {
			if err := json.Unmarshal([]byte(row.Tags), &tags); err != nil {
				return nil, fmt.Errorf("node: 标签解析失败: %w", err)
			}
		}
		var relays []DeliveryRelay
		if row.Relays != "" {
			if err := json.Unmarshal([]byte(row.Relays), &relays); err != nil {
				return nil, fmt.Errorf("node: 中转列表解析失败: %w", err)
			}
		}
		var chain *DeliveryChain
		if row.Chain != "" {
			chain = &DeliveryChain{}
			if err := json.Unmarshal([]byte(row.Chain), chain); err != nil {
				return nil, fmt.Errorf("node: 链式成员解析失败: %w", err)
			}
		}
		country := ""
		if row.CountryCode != nil {
			country = strings.TrimSpace(*row.CountryCode)
		}
		out[i] = DeliveryNodeRow{
			Chain: chain,
			ID:    row.ID, ServerID: row.ServerID, Name: row.Name, NodeType: row.NodeType,
			Host: row.Host, Port: row.Port, ProtocolConfig: row.ProtocolConfig, TrafficRate: row.TrafficRate,
			RateSchedule: row.RateSchedule, ECHConfigList: row.ECHConfigList, SelfCertFingerprint: row.SelfCertFP, Relays: relays, RelayOnly: row.RelayOnly,
			HeartbeatFresh: row.HeartbeatFresh, Degraded: row.Degraded, PoolGroupIDs: groups, Tags: tags,
			CountryCode: country,
		}
	}
	return out, nil
}

// parseUUIDList 解析逗号分隔的 uuid 列表；空串是空列表。
func parseUUIDList(s string) ([]uuid.UUID, error) {
	if s == "" {
		return nil, nil
	}
	parts := strings.Split(s, ",")
	out := make([]uuid.UUID, len(parts))
	for i, p := range parts {
		id, err := uuid.Parse(p)
		if err != nil {
			return nil, fmt.Errorf("node: 池的用户组名单解析失败: %w", err)
		}
		out[i] = id
	}
	return out, nil
}
