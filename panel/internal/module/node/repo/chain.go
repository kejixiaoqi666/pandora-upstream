package repo

// 入口链式组（chain_groups / chain_members / chain_member_usage_hourly，迁移 00158）的数据访问层。
// 成员不是 nodes 行：同机端口门禁不许同端口两个节点，成员不占入口端口、不进名单与配置文档。

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/pkg/db"
)

var (
	// ErrChainNameTaken 表示链式组名称已被占用（chain_groups_name_key）。
	ErrChainNameTaken = errors.New("node: 链式组名称已存在")
	// ErrChainEntryTaken 表示这个入口节点已经有链式组（chain_groups_entry_key）。
	ErrChainEntryTaken = errors.New("node: 入口节点已有链式组")
	// ErrChainLandingTaken 表示这个落地已在组内（chain_members_landing_key）。
	ErrChainLandingTaken = errors.New("node: 落地已在组内")
	// ErrChainCheck 表示写入不满足链式表的 CHECK 约束。
	ErrChainCheck = errors.New("node: 链式数据不满足库约束")
)

var chainErrs = db.ConstraintErrors{
	ByCode: map[string]error{db.CodeCheck: ErrChainCheck},
	ByName: map[string]error{
		"chain_groups_name_key":     ErrChainNameTaken,
		"chain_groups_entry_key":    ErrChainEntryTaken,
		"chain_members_landing_key": ErrChainLandingTaken,
	},
}

func chainErr(err error) error { return chainErrs.Map(err) }

const chainGroupColumns = "id, name, entry_node_id, link_protocol, next_code, enabled, route_enabled, row_version, created_at, updated_at"

const chainMemberColumns = "id, group_id, code, landing_node_id, external_outbound, link_node_id, link_port, name, traffic_rate_factor, enabled, sort_order, route_group_id, array_to_string(route_rules_off, ',') AS route_rules_off, row_version, created_at, updated_at"

// ChainGroups 列出全部链式组，按创建先后。
func (r *Repo) ChainGroups(ctx context.Context) ([]model.ChainGroup, error) {
	var out []model.ChainGroup
	err := r.d.Conn(ctx).Raw("SELECT " + chainGroupColumns + " FROM chain_groups ORDER BY created_at, id").Scan(&out).Error
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.ChainGroup{}
	}
	return out, nil
}

// ChainGroupByID 读一个链式组；forUpdate 时加行锁。
func (r *Repo) ChainGroupByID(ctx context.Context, id uuid.UUID, forUpdate bool) (model.ChainGroup, bool, error) {
	var g model.ChainGroup
	err := r.d.Conn(ctx).Raw(
		"SELECT "+chainGroupColumns+" FROM chain_groups WHERE id = ?"+forUpdateSuffix(forUpdate), id,
	).Scan(&g).Error
	if err != nil {
		return model.ChainGroup{}, false, err
	}
	return g, g.ID != uuid.Nil, nil
}

// ChainGroupByEntry 按入口节点读它的链式组（没有则 found 为 false）。
func (r *Repo) ChainGroupByEntry(ctx context.Context, entryNodeID uuid.UUID) (model.ChainGroup, bool, error) {
	var g model.ChainGroup
	err := r.d.Conn(ctx).Raw(
		"SELECT "+chainGroupColumns+" FROM chain_groups WHERE entry_node_id = ?", entryNodeID,
	).Scan(&g).Error
	if err != nil {
		return model.ChainGroup{}, false, err
	}
	return g, g.ID != uuid.Nil, nil
}

type chainInserted struct {
	ID         uuid.UUID `gorm:"column:id"`
	RowVersion int64     `gorm:"column:row_version"`
	CreatedAt  time.Time `gorm:"column:created_at"`
	UpdatedAt  time.Time `gorm:"column:updated_at"`
}

// InsertChainGroup 插入一个链式组，回填 ID、RowVersion、时间戳。
func (r *Repo) InsertChainGroup(ctx context.Context, g *model.ChainGroup) error {
	var got chainInserted
	err := r.d.Conn(ctx).Raw(`INSERT INTO chain_groups (name, entry_node_id, link_protocol, enabled)
		VALUES (?, ?, ?, ?) RETURNING id, row_version, created_at, updated_at`,
		g.Name, g.EntryNodeID, g.LinkProtocol, g.Enabled,
	).Scan(&got).Error
	if err != nil {
		return chainErr(err)
	}
	g.ID, g.RowVersion, g.CreatedAt, g.UpdatedAt = got.ID, got.RowVersion, got.CreatedAt, got.UpdatedAt
	g.NextCode = 1
	return nil
}

// UpdateChainGroup 修改组名、链路协议、启停与路由总开关并推进 row_version，返回是否命中一行。
func (r *Repo) UpdateChainGroup(ctx context.Context, id uuid.UUID, expected int64, g *model.ChainGroup) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE chain_groups SET name = ?, link_protocol = ?, enabled = ?,
		route_enabled = ?,
		row_version = row_version + 1, updated_at = now() WHERE id = ? AND row_version = ?`,
		g.Name, g.LinkProtocol, g.Enabled, g.RouteEnabled, id, expected)
	if res.Error != nil {
		return false, chainErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// DeleteChainGroup 按 id 与 row_version 删除链式组（成员随外键级联删除）。
func (r *Repo) DeleteChainGroup(ctx context.Context, id uuid.UUID, expected int64) (bool, error) {
	res := r.d.Conn(ctx).Exec(`DELETE FROM chain_groups WHERE id = ? AND row_version = ?`, id, expected)
	if res.Error != nil {
		return false, chainErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ChainMembersByGroup 列出一个组的全部成员（含停用），按 sort_order, code 排序。
func (r *Repo) ChainMembersByGroup(ctx context.Context, groupID uuid.UUID) ([]model.ChainMember, error) {
	var out []model.ChainMember
	err := r.d.Conn(ctx).Raw(
		"SELECT "+chainMemberColumns+" FROM chain_members WHERE group_id = ? ORDER BY sort_order, code", groupID,
	).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.ChainMember{}
	}
	return out, nil
}

// ChainMembersByGroups 一条 SQL 取多个组的成员，按组内顺序。
func (r *Repo) ChainMembersByGroups(ctx context.Context, groupIDs []uuid.UUID) ([]model.ChainMember, error) {
	if len(groupIDs) == 0 {
		return []model.ChainMember{}, nil
	}
	var out []model.ChainMember
	err := r.d.Conn(ctx).Raw(
		"SELECT "+chainMemberColumns+" FROM chain_members WHERE group_id IN ? ORDER BY group_id, sort_order, code", groupIDs,
	).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.ChainMember{}
	}
	return out, nil
}

// ChainMemberByID 读单个成员；forUpdate 时加行锁。
func (r *Repo) ChainMemberByID(ctx context.Context, id uuid.UUID, forUpdate bool) (model.ChainMember, bool, error) {
	var m model.ChainMember
	err := r.d.Conn(ctx).Raw(
		"SELECT "+chainMemberColumns+" FROM chain_members WHERE id = ?"+forUpdateSuffix(forUpdate), id,
	).Scan(&m).Error
	if err != nil {
		return model.ChainMember{}, false, err
	}
	return m, m.ID != uuid.Nil, nil
}

type chainCodeRow struct {
	Code int `gorm:"column:code"`
}

// TakeChainCode 取走组的下一个成员编号并加一（只增不回收）；调用方须已锁住组行。
func (r *Repo) TakeChainCode(ctx context.Context, groupID uuid.UUID) (int, error) {
	var row chainCodeRow
	err := r.d.Conn(ctx).Raw(
		"UPDATE chain_groups SET next_code = next_code + 1 WHERE id = ? RETURNING next_code - 1 AS code", groupID,
	).Scan(&row).Error
	return row.Code, err
}

// InsertChainMember 插入一个成员，回填 ID、RowVersion、时间戳；Code 由调用方先 TakeChainCode。
func (r *Repo) InsertChainMember(ctx context.Context, m *model.ChainMember) error {
	var got chainInserted
	err := r.d.Conn(ctx).Raw(`INSERT INTO chain_members
		(group_id, code, landing_node_id, external_outbound, link_node_id, link_port, name, traffic_rate_factor, enabled, sort_order)
		VALUES (?, ?, ?, ?::jsonb, ?, ?, ?, ?, ?, ?) RETURNING id, row_version, created_at, updated_at`,
		m.GroupID, m.Code, nullUUID(m.LandingNodeID), m.ExternalOutbound, m.LinkNodeID, m.LinkPort, m.Name, m.TrafficRateFactor, m.Enabled, m.SortOrder,
	).Scan(&got).Error
	if err != nil {
		return chainErr(err)
	}
	m.ID, m.RowVersion, m.CreatedAt, m.UpdatedAt = got.ID, got.RowVersion, got.CreatedAt, got.UpdatedAt
	return nil
}

// UpdateChainMember 修改成员的名字、倍率、启停、排序、路由组、关掉的规则、外部出站并推进 row_version。
// RouteRulesOff 是逗号分隔的规则键（service 已校验只含十六进制）。
func (r *Repo) UpdateChainMember(ctx context.Context, id uuid.UUID, expected int64, m *model.ChainMember) (bool, error) {
	res := r.d.Conn(ctx).Exec(`UPDATE chain_members SET name = ?, traffic_rate_factor = ?, enabled = ?, sort_order = ?, route_group_id = ?,
		route_rules_off = string_to_array(?, ',')::text[], external_outbound = ?::jsonb,
		row_version = row_version + 1, updated_at = now() WHERE id = ? AND row_version = ?`,
		m.Name, m.TrafficRateFactor, m.Enabled, m.SortOrder, m.RouteGroupID, m.RouteRulesOff, m.ExternalOutbound, id, expected)
	if res.Error != nil {
		return false, chainErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// SetChainMemberLink 写成员的内部链路节点与端口（自动分配后回填）；两者要么都有要么都空。
func (r *Repo) SetChainMemberLink(ctx context.Context, id uuid.UUID, linkNodeID *uuid.UUID, linkPort *int) error {
	res := r.d.Conn(ctx).Exec(`UPDATE chain_members SET link_node_id = ?, link_port = ?,
		row_version = row_version + 1, updated_at = now() WHERE id = ?`, linkNodeID, linkPort, id)
	return chainErr(res.Error)
}

// DeleteChainMember 按 id 与 row_version 删除成员。
func (r *Repo) DeleteChainMember(ctx context.Context, id uuid.UUID, expected int64) (bool, error) {
	res := r.d.Conn(ctx).Exec(`DELETE FROM chain_members WHERE id = ? AND row_version = ?`, id, expected)
	if res.Error != nil {
		return false, chainErr(res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ReorderChainMembers 按 ids 的先后重写组内 sort_order（0,1,2…），只动属于该组的成员，返回命中行数。
func (r *Repo) ReorderChainMembers(ctx context.Context, groupID uuid.UUID, ids []uuid.UUID) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	res := r.d.Conn(ctx).Exec(`UPDATE chain_members m SET sort_order = o.ord - 1, row_version = m.row_version + 1, updated_at = now()
		FROM unnest(?::uuid[]) WITH ORDINALITY AS o(id, ord)
		WHERE m.id = o.id AND m.group_id = ? AND m.sort_order <> o.ord - 1`, uuidArray(ids), groupID)
	return res.RowsAffected, res.Error
}

type portRow struct {
	Port int `gorm:"column:port"`
}

// ServerPortsInUse 列出一台服务器上已被占用的端口：未退役节点的监听端口，加上落在这台服务器上的成员链路端口。
func (r *Repo) ServerPortsInUse(ctx context.Context, serverID uuid.UUID) ([]int, error) {
	var rows []portRow
	err := r.d.Conn(ctx).Raw(`SELECT server_port AS port FROM nodes
		WHERE server_id = ? AND deleted_at IS NULL AND serving_status <> 'retired' AND server_port IS NOT NULL
		UNION
		SELECT cm.link_port AS port FROM chain_members cm
		JOIN nodes ln ON ln.id = cm.landing_node_id
		WHERE ln.server_id = ? AND cm.link_port IS NOT NULL`, serverID, serverID).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]int, len(rows))
	for i, p := range rows {
		out[i] = p.Port
	}
	return out, nil
}

// ChainLinkNodeIDs 从这些节点里挑出是内部链路节点的（被某个成员的 link_node_id 引用）。
func (r *Repo) ChainLinkNodeIDs(ctx context.Context, nodeIDs []uuid.UUID) ([]uuid.UUID, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	var out []uuid.UUID
	err := r.d.Conn(ctx).Raw(`SELECT link_node_id FROM chain_members WHERE link_node_id IN ?`, nodeIDs).Scan(&out).Error
	return out, err
}

// ChainLinkRef 是一个内部链路节点所属的成员（组与编号）。
type ChainLinkRef struct {
	LinkNodeID uuid.UUID `gorm:"column:link_node_id"`
	GroupID    uuid.UUID `gorm:"column:group_id"`
	Code       int       `gorm:"column:code"`
}

// ChainLinkRefs 从这些节点里挑出在这台服务器上的内部链路节点，连同它们所属的组与成员编号。
// 限定服务器：成员用量来自节点上报，一台服务器只能给自己机器上的链路节点记用量，报别人的不认。
func (r *Repo) ChainLinkRefs(ctx context.Context, serverID uuid.UUID, nodeIDs []uuid.UUID) ([]ChainLinkRef, error) {
	if len(nodeIDs) == 0 {
		return nil, nil
	}
	var out []ChainLinkRef
	err := r.d.Conn(ctx).Raw(`SELECT cm.link_node_id, cm.group_id, cm.code
		FROM chain_members cm JOIN nodes n ON n.id = cm.link_node_id
		WHERE cm.link_node_id IN ? AND n.server_id = ?`, nodeIDs, serverID).Scan(&out).Error
	return out, err
}

// ChainFactorRow 是一个链式组成员的倍率，连同组的入口节点。
type ChainFactorRow struct {
	EntryNodeID uuid.UUID       `gorm:"column:entry_node_id"`
	GroupID     uuid.UUID       `gorm:"column:group_id"`
	Code        int             `gorm:"column:code"`
	Factor      decimal.Decimal `gorm:"column:traffic_rate_factor"`
}

// ChainMemberFactors 读这些链式组的成员倍率（带组的入口节点，调用方据此只认挂在上报节点名下的组），流量计费用。
// 按组 ID 查：编号只在组内单调，删组重建后会重用，旧组的迟到上报查不到新组的成员（调用方按 1 计）。
// 不看组与成员的启停：已经走过的流量按它走的那个成员计；成员删了就查不到，同样按 1。
func (r *Repo) ChainMemberFactors(ctx context.Context, groupIDs []uuid.UUID) ([]ChainFactorRow, error) {
	if len(groupIDs) == 0 {
		return nil, nil
	}
	var rows []ChainFactorRow
	err := r.d.Conn(ctx).Raw(`SELECT g.entry_node_id, g.id AS group_id, cm.code, cm.traffic_rate_factor
		FROM chain_groups g JOIN chain_members cm ON cm.group_id = g.id
		WHERE g.id IN ?`, groupIDs).Scan(&rows).Error
	return rows, err
}

// ChainLinkedMembersByLanding 列出以这个节点为落地、且已开通链路的成员。
func (r *Repo) ChainLinkedMembersByLanding(ctx context.Context, landingNodeID uuid.UUID) ([]model.ChainMember, error) {
	var out []model.ChainMember
	err := r.d.Conn(ctx).Raw(
		"SELECT "+chainMemberColumns+" FROM chain_members WHERE landing_node_id = ? AND link_node_id IS NOT NULL FOR UPDATE", landingNodeID,
	).Scan(&out).Error
	return out, err
}

// ChainLinkedMembersByServer 列出落地节点在这台服务器上、且已开通链路的成员。
func (r *Repo) ChainLinkedMembersByServer(ctx context.Context, serverID uuid.UUID) ([]model.ChainMember, error) {
	var out []model.ChainMember
	err := r.d.Conn(ctx).Raw(`SELECT cm.id, cm.group_id, cm.code, cm.landing_node_id, cm.external_outbound, cm.link_node_id, cm.link_port, cm.name,
		cm.traffic_rate_factor, cm.enabled, cm.sort_order, cm.route_group_id, array_to_string(cm.route_rules_off, ',') AS route_rules_off,
		cm.row_version, cm.created_at, cm.updated_at
		FROM chain_members cm JOIN nodes ln ON ln.id = cm.landing_node_id
		WHERE ln.server_id = ? AND cm.link_node_id IS NOT NULL FOR UPDATE OF cm`, serverID).Scan(&out).Error
	return out, err
}

// ChainEntryRow 是入口节点配置文档里 chain 段的一行：编号、链路节点、链路端口与地址。
type ChainEntryRow struct {
	EntryNodeID uuid.UUID `gorm:"column:entry_node_id"`
	GroupID     uuid.UUID `gorm:"column:group_id"`
	Code        int       `gorm:"column:code"`
	LinkNodeID  uuid.UUID `gorm:"column:link_node_id"`
	LinkPort    int       `gorm:"column:link_port"`
	Host        string    `gorm:"column:host"`
	// External 是外部落地的出站 JSON（迁移 00230）；非空时 LinkNodeID 为零值、不走内部链路。
	External *string `gorm:"column:external_outbound"`
	// RouteGroupID 是这个成员选的路由组，只在组的路由总开关打开时非空（迁移 00181）。
	RouteGroupID *uuid.UUID `gorm:"column:route_group_id"`
	// RouteRulesOff 是这个成员关掉的所选路由组规则键，逗号分隔（迁移 00182）；空 = 全开。
	RouteRulesOff string `gorm:"column:route_rules_off"`
}

// ChainEntries 读这些入口节点的链式组成员（组与成员都启用；自己的落地要链路已开通且链路节点未删除，外部落地直接算），按入口、编号排序。
func (r *Repo) ChainEntries(ctx context.Context, entryNodeIDs []uuid.UUID) ([]ChainEntryRow, error) {
	if len(entryNodeIDs) == 0 {
		return nil, nil
	}
	var out []ChainEntryRow
	err := r.d.Conn(ctx).Raw(`SELECT g.entry_node_id, g.id AS group_id, cm.code, cm.link_node_id, coalesce(cm.link_port, 0) AS link_port,
		coalesce(ln.server_host, '') AS host, cm.external_outbound::text AS external_outbound,
		CASE WHEN g.route_enabled THEN cm.route_group_id END AS route_group_id,
		array_to_string(cm.route_rules_off, ',') AS route_rules_off
		FROM chain_groups g
		JOIN chain_members cm ON cm.group_id = g.id
		LEFT JOIN nodes ln ON ln.id = cm.link_node_id AND ln.deleted_at IS NULL
		WHERE g.entry_node_id IN ? AND g.enabled AND cm.enabled
		  AND (cm.external_outbound IS NOT NULL OR (cm.link_node_id IS NOT NULL AND ln.id IS NOT NULL))
		ORDER BY g.entry_node_id, cm.code`, entryNodeIDs).Scan(&out).Error
	return out, err
}

// SetServerRole 改服务器的链式角色并推进 row_version。
func (r *Repo) SetServerRole(ctx context.Context, id uuid.UUID, role string) error {
	res := r.d.Conn(ctx).Exec(`UPDATE servers SET role = ?, row_version = row_version + 1, updated_at = now()
		WHERE id = ? AND deleted_at IS NULL`, role, id)
	return chainErr(res.Error)
}

// ServerHasChainGroup 报告这台服务器上是否有节点做了链式组的入口。
func (r *Repo) ServerHasChainGroup(ctx context.Context, serverID uuid.UUID) (bool, error) {
	var has bool
	err := r.d.Conn(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM chain_groups g JOIN nodes n ON n.id = g.entry_node_id
		WHERE n.server_id = ?)`, serverID).Scan(&has).Error
	return has, err
}

// AddChainMemberUsage 把一小时的成员用量累加进汇总表（同组同编号同小时合并）。
func (r *Repo) AddChainMemberUsage(ctx context.Context, groupID uuid.UUID, code int, hour time.Time, up, down int64) error {
	return r.d.Conn(ctx).Exec(`INSERT INTO chain_member_usage_hourly (group_id, member_code, hour, upload, download)
		VALUES (?, ?, date_trunc('hour', ?::timestamptz), ?, ?)
		ON CONFLICT (group_id, member_code, hour)
		DO UPDATE SET upload = chain_member_usage_hourly.upload + EXCLUDED.upload,
		              download = chain_member_usage_hourly.download + EXCLUDED.download`,
		groupID, code, hour, up, down).Error
}

// ChainMemberUsage 读一个组某时间窗内每个成员的用量合计。
func (r *Repo) ChainMemberUsage(ctx context.Context, groupID uuid.UUID, since time.Time) ([]model.ChainMemberUsage, error) {
	var out []model.ChainMemberUsage
	err := r.d.Conn(ctx).Raw(`SELECT group_id, member_code, ? ::timestamptz AS hour,
		sum(upload)::bigint AS upload, sum(download)::bigint AS download
		FROM chain_member_usage_hourly WHERE group_id = ? AND hour >= ? GROUP BY group_id, member_code ORDER BY member_code`,
		since, groupID, since).Scan(&out).Error
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.ChainMemberUsage{}
	}
	return out, nil
}

// PurgeChainMemberUsage 删一批 hour 早于 before 的链式成员小时用量（最多 batch 行）。
func (r *Repo) PurgeChainMemberUsage(ctx context.Context, before time.Time, batch int) (int64, error) {
	res := r.d.Conn(ctx).Exec(`
		DELETE FROM chain_member_usage_hourly a
		 USING (SELECT group_id, member_code, hour
		          FROM chain_member_usage_hourly
		         WHERE hour < ?
		         ORDER BY hour
		         LIMIT ?) d
		 WHERE a.group_id = d.group_id AND a.member_code = d.member_code AND a.hour = d.hour`,
		before, batch)
	return res.RowsAffected, res.Error
}

// RouteGroupsEnabledRouting 读一批路由组的出站与已启用规则（两条 SQL），按组、出站 sort_order/tag、规则 priority/sort_order 排序。
func (r *Repo) RouteGroupsEnabledRouting(ctx context.Context, groupIDs []uuid.UUID) ([]model.NodeOutbound, []model.NodeRoute, error) {
	if len(groupIDs) == 0 {
		return nil, nil, nil
	}
	var outs []model.NodeOutbound
	if err := r.d.Conn(ctx).Raw(
		`SELECT id, node_id, group_id, tag, type, settings::text AS settings, sort_order, created_at
		 FROM node_outbounds WHERE group_id IN ? ORDER BY group_id, sort_order, tag`, groupIDs,
	).Scan(&outs).Error; err != nil {
		return nil, nil, err
	}
	var routes []model.NodeRoute
	if err := r.d.Conn(ctx).Raw(
		`SELECT id, node_id, group_id, priority, sort_order, matcher::text AS matcher, outbound_tag, enabled, note, audit_id, created_at
		 FROM node_routes WHERE group_id IN ? AND enabled ORDER BY group_id, priority, sort_order`, groupIDs,
	).Scan(&routes).Error; err != nil {
		return nil, nil, err
	}
	return outs, routes, nil
}

// ChainGroupsRoutingVia 数启用中、打开了路由总开关的链式组里选了这个路由组的启用成员（改组路由或删组时据此决定要不要推配置纪元）。
func (r *Repo) ChainGroupsRoutingVia(ctx context.Context, routeGroupID uuid.UUID) (int64, error) {
	var n int64
	err := r.d.Conn(ctx).Raw(
		`SELECT count(*) FROM chain_members cm JOIN chain_groups g ON g.id = cm.group_id
		 WHERE cm.route_group_id = ? AND cm.enabled AND g.route_enabled AND g.enabled`, routeGroupID,
	).Scan(&n).Error
	return n, err
}

// RoutedChainRouteGroupIDs 读启用中、打开了路由总开关的链式组里启用成员选的路由组（去重）；解锁出口探测据此挑出口。
func (r *Repo) RoutedChainRouteGroupIDs(ctx context.Context) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	err := r.d.Conn(ctx).Raw(
		`SELECT DISTINCT cm.route_group_id FROM chain_members cm JOIN chain_groups g ON g.id = cm.group_id
		 WHERE cm.enabled AND cm.route_group_id IS NOT NULL AND g.route_enabled AND g.enabled ORDER BY 1`,
	).Scan(&ids).Error
	return ids, err
}

// EntryServerIDs 读一批入口节点所在的服务器（未删除、已绑服务器的才有）：节点 id → 服务器 id。
func (r *Repo) EntryServerIDs(ctx context.Context, nodeIDs []uuid.UUID) (map[uuid.UUID]uuid.UUID, error) {
	out := map[uuid.UUID]uuid.UUID{}
	if len(nodeIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		ID       uuid.UUID `gorm:"column:id"`
		ServerID uuid.UUID `gorm:"column:server_id"`
	}
	if err := r.d.Conn(ctx).Raw(
		`SELECT id, server_id FROM nodes WHERE id IN ? AND server_id IS NOT NULL AND deleted_at IS NULL`, nodeIDs,
	).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		out[row.ID] = row.ServerID
	}
	return out, nil
}

// nullUUID 把零值 id 写成 NULL（外部落地成员没有落地节点）。
func nullUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}
