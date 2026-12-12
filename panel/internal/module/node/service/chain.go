package service

// 入口链式组（chain_groups / chain_members，迁移 00158）的业务层。
// 一个入口节点一组，组下挂多个落地成员：成员不是 nodes 行、不占入口端口；订阅里一个成员一条线路，
// 每条线路用（用户、组、编号）派生的独立凭据，入口节点按凭据认出走哪个落地。用户扣量仍只按入口节点记，倍率 = 入口倍率 × 成员倍率（节点按成员编号分开上报，见 traffic_ingest.go）。
// 加成员时在 chain_link.go 里同事务开通到落地的内部链路节点（link_node_id / link_port），移除成员或删组时一起撤掉。

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/module/node/repo"
	"github.com/aegispanel/aegis/internal/pkg/errs"
)

// chainMembersMax 是一个组最多挂的落地数。
const chainMembersMax = 50

// chainEntryTypes 是能做入口的协议：认证阶段能区分身份、且出站可按身份选路的那几种。
var chainEntryTypes = map[string]bool{"mieru": true, "anytls": true, "vless": true}

// ChainGroup 是后台看到的一个链式组。
type ChainGroup struct {
	ID           uuid.UUID
	Name         string
	EntryNodeID  uuid.UUID
	LinkProtocol string
	Enabled      bool
	// RouteEnabled 是路由总开关，路由组选在各成员上（chain_route.go）；RouteNote 非空表示开关开着但没生效的原因。
	RouteEnabled bool
	RouteNote    string
	// RouteExits 是成员所选路由组各出口的探测状态（开关开着才填，同名出口取最坏的，route_exit_health.go）
	RouteExits []RouteExitStatus
	RowVersion int64
	Members    []ChainMember
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// ChainMember 是组内一个落地。
type ChainMember struct {
	ID      uuid.UUID
	GroupID uuid.UUID
	Code    int
	// LandingNodeID 是自己的落地节点；外部落地为零值。
	LandingNodeID uuid.UUID
	// External 是外部落地的出站（迁移 00230），与 LandingNodeID 二选一。
	External          *ChainExternal
	LinkNodeID        *uuid.UUID
	LinkPort          *int
	Name              *string
	TrafficRateFactor decimal.Decimal
	Enabled           bool
	SortOrder         int
	// RouteGroupID 是这个落地选的路由组；空 = 不开路由。
	RouteGroupID *uuid.UUID
	// RouteRulesOff 是这个落地关掉的所选路由组规则键（chain_route_rules.go）；空 = 全开。
	RouteRulesOff []string
	RowVersion    int64
}

// ChainGroupInput 是新建链式组的输入；Enabled 为 nil 取 true，LinkProtocol 空取 ss2022。
type ChainGroupInput struct {
	Name         string
	EntryNodeID  uuid.UUID
	LinkProtocol string
	Enabled      *bool
}

// ChainGroupPatch 是改组的输入：给了的字段才改。
type ChainGroupPatch struct {
	RowVersion   int64
	Name         *string
	LinkProtocol *string
	Enabled      *bool
	RouteEnabled *bool
}

// OptionalUUID 区分「没给」与「给了空」。
type OptionalUUID struct {
	Set   bool
	Value *uuid.UUID
}

// ChainMemberInput 是加成员的输入；Name 空沿用落地节点名，TrafficRateFactor 为 nil 取 1。
// External 非空时是外部落地：LandingNodeID 须为零值、Name 必填（没有落地节点名可沿用）。
type ChainMemberInput struct {
	LandingNodeID     uuid.UUID
	External          *ChainExternal
	Name              *string
	TrafficRateFactor *decimal.Decimal
	Enabled           *bool
}

// ChainMemberPatch 是改成员的输入；Name 的 Set 且 Value 为 nil 表示清空（沿用落地节点名）。
type ChainMemberPatch struct {
	RowVersion        int64
	Name              OptionalString
	TrafficRateFactor *decimal.Decimal
	Enabled           *bool
	// RouteGroup 的 Set 且 Value 为 nil 表示不选路由组（这个落地不开路由）。
	RouteGroup OptionalUUID
	// RouteRulesOff 非 nil 时整体替换关掉的规则键（须属于所选路由组的启用规则）；换路由组且没给时清空。
	RouteRulesOff *[]string
	// External 非 nil 时替换外部落地的出站；只对外部落地成员有效。
	External *ChainExternal
}

func chainVersionConflict(current int64) error {
	return &errs.Error{
		Code:    errs.Conflict,
		Message: "链式组已被其他管理员修改，请刷新后重试",
		Fields:  map[string]string{"row_version": fmt.Sprintf("current=%d", current)},
	}
}

func chainMapDBErr(err error) error {
	switch {
	case errors.Is(err, repo.ErrChainNameTaken):
		return errs.Newf(errs.Conflict, "链式组名称已存在")
	case errors.Is(err, repo.ErrChainEntryTaken):
		return errs.Newf(errs.Conflict, "这个入口节点已经有链式组")
	case errors.Is(err, repo.ErrChainLandingTaken):
		return errs.Newf(errs.Conflict, "这个落地已在组内")
	case errors.Is(err, repo.ErrChainCheck):
		return errs.Newf(errs.ValidationFailed, "链式数据不合法")
	}
	return err
}

func chainLinkProtocol(raw string) (string, error) {
	switch p := strings.TrimSpace(raw); p {
	case "":
		return model.ChainLinkSS2022, nil
	case model.ChainLinkSS2022, model.ChainLinkReality:
		return p, nil
	}
	return "", inventoryInvalid("link_protocol", "只能是 ss2022 或 reality")
}

func chainRate(r *decimal.Decimal) (decimal.Decimal, error) {
	if r == nil {
		return decimal.NewFromInt(1), nil
	}
	if err := nodeCheckRate(*r); err != nil {
		return decimal.Zero, err
	}
	return *r, nil
}

func chainOptionalName(raw *string) (*string, error) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return nil, nil
	}
	v, err := nodeValidateName(*raw)
	if err != nil {
		return nil, err
	}
	return &v, nil
}

func chainMemberFromModel(m model.ChainMember) ChainMember {
	return ChainMember{
		ID: m.ID, GroupID: m.GroupID, Code: m.Code, LandingNodeID: m.LandingNodeID, External: parseChainExternal(m.ExternalOutbound),
		LinkNodeID: m.LinkNodeID, LinkPort: m.LinkPort, Name: m.Name,
		TrafficRateFactor: m.TrafficRateFactor, Enabled: m.Enabled, SortOrder: m.SortOrder, RouteGroupID: m.RouteGroupID,
		RouteRulesOff: splitRulesOff(m.RouteRulesOff), RowVersion: m.RowVersion,
	}
}

func chainGroupFromModel(g model.ChainGroup, members []model.ChainMember) ChainGroup {
	out := ChainGroup{
		ID: g.ID, Name: g.Name, EntryNodeID: g.EntryNodeID, LinkProtocol: g.LinkProtocol,
		Enabled: g.Enabled, RouteEnabled: g.RouteEnabled, RowVersion: g.RowVersion, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt,
		Members: make([]ChainMember, len(members)),
	}
	for i, m := range members {
		out.Members[i] = chainMemberFromModel(m)
	}
	return out
}

// ListChainGroups 列出全部链式组及成员，两条 SQL。
func (s *Service) ListChainGroups(ctx context.Context) ([]ChainGroup, error) {
	groups, err := s.repo.ChainGroups(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, len(groups))
	for i, g := range groups {
		ids[i] = g.ID
	}
	members, err := s.repo.ChainMembersByGroups(ctx, ids)
	if err != nil {
		return nil, err
	}
	byGroup := make(map[uuid.UUID][]model.ChainMember, len(groups))
	for _, m := range members {
		byGroup[m.GroupID] = append(byGroup[m.GroupID], m)
	}
	out := make([]ChainGroup, len(groups))
	for i, g := range groups {
		out[i] = chainGroupFromModel(g, byGroup[g.ID])
	}
	if err := s.fillChainRouteNotes(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetChainGroup 读单个链式组及成员。
func (s *Service) GetChainGroup(ctx context.Context, id uuid.UUID) (ChainGroup, error) {
	g, found, err := s.repo.ChainGroupByID(ctx, id, false)
	if err != nil {
		return ChainGroup{}, err
	}
	if !found {
		return ChainGroup{}, errs.New(errs.NotFound)
	}
	members, err := s.repo.ChainMembersByGroup(ctx, id)
	if err != nil {
		return ChainGroup{}, err
	}
	out := []ChainGroup{chainGroupFromModel(g, members)}
	if err := s.fillChainRouteNotes(ctx, out); err != nil {
		return ChainGroup{}, err
	}
	return out[0], nil
}

// CreateChainGroup 以一个入口节点新建链式组：入口节点要未退役、协议能做入口、所在服务器角色是入口。
func (s *Service) CreateChainGroup(ctx context.Context, in ChainGroupInput) (ChainGroup, error) {
	name, err := nodeValidateName(in.Name)
	if err != nil {
		return ChainGroup{}, err
	}
	link, err := chainLinkProtocol(in.LinkProtocol)
	if err != nil {
		return ChainGroup{}, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	var created model.ChainGroup
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		entry, found, err := s.repo.NodeByID(ctx, in.EntryNodeID, true)
		if err != nil {
			return err
		}
		if !found {
			return inventoryInvalid("entry_node_id", "入口节点不存在")
		}
		if entry.ServingStatus == NodeRetired {
			return inventoryConflict("入口节点已退役")
		}
		if entry.NodeType == nil || !chainEntryTypes[*entry.NodeType] {
			return inventoryInvalid("entry_node_id", "入口节点的协议要是 mieru、anytls 或 vless")
		}
		if entry.ServerID == nil {
			return inventoryInvalid("entry_node_id", "入口节点要先绑定服务器")
		}
		srv, found, err := s.repo.ServerByID(ctx, *entry.ServerID, false)
		if err != nil {
			return err
		}
		if !found || srv.Role != model.ServerRoleEntry {
			return inventoryInvalid("entry_node_id", "入口节点所在的服务器要先设为入口角色")
		}
		g := model.ChainGroup{Name: name, EntryNodeID: in.EntryNodeID, LinkProtocol: link, Enabled: enabled}
		if err := s.repo.InsertChainGroup(ctx, &g); err != nil {
			return chainMapDBErr(err)
		}
		created = g
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: "node.chain_group_create", ResourceType: "chain_group", ResourceID: &g.ID,
			Data: map[string]any{"name": g.Name, "entry_node_id": g.EntryNodeID, "link_protocol": g.LinkProtocol},
		}); err != nil {
			return err
		}
		s.MarkLinesChanged(ctx)
		return nil
	})
	if err != nil {
		return ChainGroup{}, err
	}
	return chainGroupFromModel(created, nil), nil
}

// PatchChainGroup 改组名、链路协议、启停。
func (s *Service) PatchChainGroup(ctx context.Context, id uuid.UUID, in ChainGroupPatch) (ChainGroup, error) {
	if in.RowVersion <= 0 {
		return ChainGroup{}, inventoryInvalid("row_version", nodeRowVersionHint)
	}
	var name, link *string
	if in.Name != nil {
		v, err := nodeValidateName(*in.Name)
		if err != nil {
			return ChainGroup{}, err
		}
		name = &v
	}
	if in.LinkProtocol != nil {
		v, err := chainLinkProtocol(*in.LinkProtocol)
		if err != nil {
			return ChainGroup{}, err
		}
		link = &v
	}
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		cur, found, err := s.repo.ChainGroupByID(ctx, id, true)
		if err != nil {
			return err
		}
		if !found {
			return errs.New(errs.NotFound)
		}
		if cur.RowVersion != in.RowVersion {
			return chainVersionConflict(cur.RowVersion)
		}
		upd := cur
		if name != nil {
			upd.Name = *name
		}
		if link != nil && *link != cur.LinkProtocol {
			members, err := s.repo.ChainMembersByGroup(ctx, id)
			if err != nil {
				return err
			}
			for _, m := range members {
				if m.LinkNodeID != nil {
					return inventoryConflict("组内已有开通的链路，先移除成员再换链路协议")
				}
			}
			upd.LinkProtocol = *link
		}
		if in.Enabled != nil {
			upd.Enabled = *in.Enabled
		}
		if err := s.applyChainRoutePatch(ctx, &upd, in); err != nil {
			return err
		}
		ok, err := s.repo.UpdateChainGroup(ctx, id, in.RowVersion, &upd)
		if err != nil {
			return chainMapDBErr(err)
		}
		if !ok {
			return chainVersionConflict(cur.RowVersion)
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: "node.chain_group_update", ResourceType: "chain_group", ResourceID: &id,
			Data: map[string]any{"before_row_version": in.RowVersion, "name": upd.Name, "link_protocol": upd.LinkProtocol, "enabled": upd.Enabled,
				"route_enabled": upd.RouteEnabled},
		}); err != nil {
			return err
		}
		s.MarkLinesChanged(ctx)
		// 停用/启用、换链路协议会改入口节点端要认的凭据表
		s.MarkConfigChanged(ctx)
		return nil
	})
	if err != nil {
		return ChainGroup{}, err
	}
	return s.GetChainGroup(ctx, id)
}

// DeleteChainGroup 删除链式组（成员级联删除）。
func (s *Service) DeleteChainGroup(ctx context.Context, id uuid.UUID, rowVersion int64) error {
	if rowVersion <= 0 {
		return inventoryInvalid("row_version", nodeRowVersionHint)
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		cur, found, err := s.repo.ChainGroupByID(ctx, id, true)
		if err != nil {
			return err
		}
		if !found {
			return errs.New(errs.NotFound)
		}
		if cur.RowVersion != rowVersion {
			return chainVersionConflict(cur.RowVersion)
		}
		members, err := s.repo.ChainMembersByGroup(ctx, id)
		if err != nil {
			return err
		}
		ok, err := s.repo.DeleteChainGroup(ctx, id, rowVersion)
		if err != nil {
			return chainMapDBErr(err)
		}
		if !ok {
			return chainVersionConflict(cur.RowVersion)
		}
		for _, m := range members {
			if m.LinkNodeID != nil {
				if err := s.dropChainLink(ctx, *m.LinkNodeID); err != nil {
					return err
				}
			}
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: "node.chain_group_delete", ResourceType: "chain_group", ResourceID: &id,
			Data: map[string]any{"name": cur.Name, "entry_node_id": cur.EntryNodeID},
		}); err != nil {
			return err
		}
		s.MarkLinesChanged(ctx)
		s.MarkConfigChanged(ctx)
		return nil
	})
}

// AddChainMember 往组里加一个落地：编号从组的 next_code 取（只增不回收），排在最后。
func (s *Service) AddChainMember(ctx context.Context, groupID uuid.UUID, in ChainMemberInput) (ChainMember, error) {
	name, err := chainOptionalName(in.Name)
	if err != nil {
		return ChainMember{}, err
	}
	rate, err := chainRate(in.TrafficRateFactor)
	if err != nil {
		return ChainMember{}, err
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	var external *string
	if in.External != nil {
		if in.LandingNodeID != uuid.Nil {
			return ChainMember{}, inventoryInvalid("landing_node_id", "外部落地不能同时选落地节点")
		}
		if name == nil {
			return ChainMember{}, inventoryInvalid("name", "外部落地要填名称")
		}
		v, err := validateChainExternal(*in.External)
		if err != nil {
			return ChainMember{}, err
		}
		external = &v
	} else if in.LandingNodeID == uuid.Nil {
		return ChainMember{}, inventoryInvalid("landing_node_id", "要选落地节点或填外部落地")
	}
	var created model.ChainMember
	err = s.tx.Do(ctx, func(ctx context.Context) error {
		g, found, err := s.repo.ChainGroupByID(ctx, groupID, true)
		if err != nil {
			return err
		}
		if !found {
			return errs.New(errs.NotFound)
		}
		if err := s.checkChainExternalGate(ctx, g.EntryNodeID, external); err != nil {
			return err
		}
		var landing model.Node
		if external == nil {
			if in.LandingNodeID == g.EntryNodeID {
				return inventoryInvalid("landing_node_id", "落地不能是入口节点自己")
			}
			l, found, err := s.repo.NodeByID(ctx, in.LandingNodeID, false)
			if err != nil {
				return err
			}
			if !found {
				return inventoryInvalid("landing_node_id", "落地节点不存在")
			}
			if l.ServingStatus == NodeRetired {
				return inventoryConflict("落地节点已退役")
			}
			if err := checkChainLinkable(g, l); err != nil {
				return err
			}
			landing = l
		}
		members, err := s.repo.ChainMembersByGroup(ctx, groupID)
		if err != nil {
			return err
		}
		if len(members) >= chainMembersMax {
			return inventoryConflict(fmt.Sprintf("每个链式组最多 %d 个落地", chainMembersMax))
		}
		next := 0
		for _, m := range members {
			if m.SortOrder >= next {
				next = m.SortOrder + 1
			}
		}
		code, err := s.repo.TakeChainCode(ctx, groupID)
		if err != nil {
			return err
		}
		m := model.ChainMember{
			GroupID: groupID, Code: code, LandingNodeID: in.LandingNodeID, ExternalOutbound: external, Name: name,
			TrafficRateFactor: rate, Enabled: enabled, SortOrder: next,
		}
		if err := s.repo.InsertChainMember(ctx, &m); err != nil {
			return chainMapDBErr(err)
		}
		if external == nil {
			if err := s.provisionChainLink(ctx, g, m, landing); err != nil {
				return err
			}
		}
		if m, _, err = s.repo.ChainMemberByID(ctx, m.ID, false); err != nil {
			return err
		}
		created = m
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: "node.chain_member_add", ResourceType: "chain_group", ResourceID: &groupID,
			Data: chainMemberAuditData(m),
		}); err != nil {
			return err
		}
		s.MarkLinesChanged(ctx)
		s.MarkConfigChanged(ctx)
		return nil
	})
	if err != nil {
		return ChainMember{}, err
	}
	return chainMemberFromModel(created), nil
}

// PatchChainMember 改成员的名字、倍率、启停、路由组、关掉的规则。
func (s *Service) PatchChainMember(ctx context.Context, id uuid.UUID, in ChainMemberPatch) (ChainMember, error) {
	if in.RowVersion <= 0 {
		return ChainMember{}, inventoryInvalid("row_version", nodeRowVersionHint)
	}
	var nameVal *string
	if in.Name.Set {
		v, err := chainOptionalName(in.Name.Value)
		if err != nil {
			return ChainMember{}, err
		}
		nameVal = v
	}
	var rate *decimal.Decimal
	if in.TrafficRateFactor != nil {
		r, err := chainRate(in.TrafficRateFactor)
		if err != nil {
			return ChainMember{}, err
		}
		rate = &r
	}
	var external *string
	if in.External != nil {
		v, err := validateChainExternal(*in.External)
		if err != nil {
			return ChainMember{}, err
		}
		external = &v
	}
	var out model.ChainMember
	err := s.tx.Do(ctx, func(ctx context.Context) error {
		cur, found, err := s.repo.ChainMemberByID(ctx, id, true)
		if err != nil {
			return err
		}
		if !found {
			return errs.New(errs.NotFound)
		}
		if cur.RowVersion != in.RowVersion {
			return chainVersionConflict(cur.RowVersion)
		}
		upd := cur
		if external != nil {
			if cur.ExternalOutbound == nil {
				return inventoryInvalid("external", "自己的落地不能改成外部落地，删掉后重新加")
			}
			if chainExternalNeedsProtoRaw(external) {
				g, found, err := s.repo.ChainGroupByID(ctx, cur.GroupID, false)
				if err != nil {
					return err
				}
				if !found {
					return errs.New(errs.NotFound)
				}
				if err := s.checkChainExternalGate(ctx, g.EntryNodeID, external); err != nil {
					return err
				}
			}
			upd.ExternalOutbound = external
		}
		if in.Name.Set {
			if nameVal == nil && cur.ExternalOutbound != nil {
				return inventoryInvalid("name", "外部落地要填名称")
			}
			upd.Name = nameVal
		}
		if rate != nil {
			upd.TrafficRateFactor = *rate
		}
		if in.Enabled != nil {
			upd.Enabled = *in.Enabled
		}
		if in.RouteGroup.Set {
			if err := s.checkRouteGroupExists(ctx, in.RouteGroup.Value); err != nil {
				return err
			}
			upd.RouteGroupID = in.RouteGroup.Value
			if !sameUUIDPtr(cur.RouteGroupID, upd.RouteGroupID) {
				upd.RouteRulesOff = "" // 换了路由组：旧组的规则键作废，新组全开
			}
		}
		if in.RouteRulesOff != nil {
			off, err := s.normalizeRulesOff(ctx, upd.RouteGroupID, *in.RouteRulesOff)
			if err != nil {
				return err
			}
			upd.RouteRulesOff = off
		}
		ok, err := s.repo.UpdateChainMember(ctx, id, in.RowVersion, &upd)
		if err != nil {
			return chainMapDBErr(err)
		}
		if !ok {
			return chainVersionConflict(cur.RowVersion)
		}
		out, _, err = s.repo.ChainMemberByID(ctx, id, false)
		if err != nil {
			return err
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: "node.chain_member_update", ResourceType: "chain_group", ResourceID: &cur.GroupID,
			Data: map[string]any{"code": cur.Code, "enabled": upd.Enabled, "traffic_rate_factor": upd.TrafficRateFactor.String(), "route_group_id": upd.RouteGroupID, "route_rules_off": splitRulesOff(upd.RouteRulesOff), "external": chainExternalAudit(upd.ExternalOutbound)},
		}); err != nil {
			return err
		}
		s.MarkLinesChanged(ctx)
		if cur.Enabled != upd.Enabled || !sameUUIDPtr(cur.RouteGroupID, upd.RouteGroupID) || cur.RouteRulesOff != upd.RouteRulesOff || external != nil {
			s.MarkConfigChanged(ctx)
		}
		return nil
	})
	if err != nil {
		return ChainMember{}, err
	}
	return chainMemberFromModel(out), nil
}

// RemoveChainMember 删一个成员；它的编号不再分配，旧订阅里的这个编号不会指到别的落地。
func (s *Service) RemoveChainMember(ctx context.Context, id uuid.UUID, rowVersion int64) error {
	if rowVersion <= 0 {
		return inventoryInvalid("row_version", nodeRowVersionHint)
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		cur, found, err := s.repo.ChainMemberByID(ctx, id, true)
		if err != nil {
			return err
		}
		if !found {
			return errs.New(errs.NotFound)
		}
		if cur.RowVersion != rowVersion {
			return chainVersionConflict(cur.RowVersion)
		}
		ok, err := s.repo.DeleteChainMember(ctx, id, rowVersion)
		if err != nil {
			return chainMapDBErr(err)
		}
		if !ok {
			return chainVersionConflict(cur.RowVersion)
		}
		if cur.LinkNodeID != nil {
			if err := s.dropChainLink(ctx, *cur.LinkNodeID); err != nil {
				return err
			}
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: "node.chain_member_remove", ResourceType: "chain_group", ResourceID: &cur.GroupID,
			Data: chainMemberAuditData(cur),
		}); err != nil {
			return err
		}
		s.MarkLinesChanged(ctx)
		s.MarkConfigChanged(ctx)
		return nil
	})
}

// ReorderChainMembers 按给定的成员 id 顺序重排组内顺序（订阅线路与列表同序）；ids 必须正好是组内全部成员。
func (s *Service) ReorderChainMembers(ctx context.Context, groupID uuid.UUID, ids []uuid.UUID) error {
	return s.tx.Do(ctx, func(ctx context.Context) error {
		if _, found, err := s.repo.ChainGroupByID(ctx, groupID, true); err != nil {
			return err
		} else if !found {
			return errs.New(errs.NotFound)
		}
		members, err := s.repo.ChainMembersByGroup(ctx, groupID)
		if err != nil {
			return err
		}
		want := make(map[uuid.UUID]bool, len(members))
		for _, m := range members {
			want[m.ID] = true
		}
		if len(ids) != len(members) {
			return inventoryInvalid("ids", "要列出组内全部成员")
		}
		for _, id := range ids {
			if !want[id] {
				return inventoryInvalid("ids", "含有不属于本组或重复的成员")
			}
			delete(want, id)
		}
		if _, err := s.repo.ReorderChainMembers(ctx, groupID, ids); err != nil {
			return chainMapDBErr(err)
		}
		if err := s.audit.Write(ctx, auditsvc.Event{
			Action: "node.chain_member_reorder", ResourceType: "chain_group", ResourceID: &groupID,
			Data: map[string]any{"count": len(ids)},
		}); err != nil {
			return err
		}
		s.MarkLinesChanged(ctx)
		return nil
	})
}

// SetServerRole 改服务器的链式角色（landing / entry / exit）。
// 已经有入口节点建了链式组的服务器不能改回非入口。
func (s *Service) SetServerRole(ctx context.Context, id uuid.UUID, role string) error {
	switch role {
	case model.ServerRoleLanding, model.ServerRoleEntry, model.ServerRoleExit:
	default:
		return inventoryInvalid("role", "只能是 landing、entry 或 exit")
	}
	return s.tx.Do(ctx, func(ctx context.Context) error {
		srv, found, err := s.repo.ServerByID(ctx, id, true)
		if err != nil {
			return err
		}
		if !found {
			return errs.New(errs.NotFound)
		}
		if srv.Role == role {
			return nil
		}
		if srv.Role == model.ServerRoleEntry {
			used, err := s.repo.ServerHasChainGroup(ctx, id)
			if err != nil {
				return err
			}
			if used {
				return inventoryConflict("这台服务器上的入口节点已有链式组，先删组再改角色")
			}
		}
		if err := s.repo.SetServerRole(ctx, id, role); err != nil {
			return chainMapDBErr(err)
		}
		return s.audit.Write(ctx, auditsvc.Event{
			Action: "node.server_role", ResourceType: "server", ResourceID: &id,
			Data: map[string]any{"from": srv.Role, "to": role},
		})
	})
}

// chainMemberAuditData 是加、删成员时审计记的内容：编号与落地节点，外部落地记类型与地址（不记口令）。
func chainMemberAuditData(m model.ChainMember) map[string]any {
	if m.ExternalOutbound != nil {
		return map[string]any{"code": m.Code, "external": chainExternalAudit(m.ExternalOutbound)}
	}
	return map[string]any{"code": m.Code, "landing_node_id": m.LandingNodeID}
}
