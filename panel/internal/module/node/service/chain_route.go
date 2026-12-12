package service

// 链式组的路由组（迁移 00180，2026-12-01 用户定「只换命中的」；迁移 00181 起选在各落地上，用户定「给什么地区就用什么解锁出口」）：
// 组的路由总开关打开时，入口节点文档里按成员选的路由组分别注入（没选的落地不注入，照旧全走落地）：
//   - 路由组的出站改名 <前缀><原名> 后接在出站末尾（第一个路由组前缀 cr-，之后 cr2-、cr3-；规则与出站组成员里引用到的同步改名），
//     不与入口已有出站同名；
//   - 路由组每条启用规则复制一份，matcher 加 chain_code = 选了这个路由组、且没关掉这条规则的成员编号（节点端同一条规则各条件是「且」；
//     迁移 00182 起各落地可关掉所选路由组里的个别规则，见 chain_route_rules.go；全部落地都关掉的规则不注入，没有规则可注入的路由组整个不注入），
//     排在链式兜底规则（chain_code → 落地）前面：命中走路由组的出站，没命中照旧去落地；
//   - 规则里的 geoip / geosite 照常改写成 rule_set 引用并并进 rule_sets；
//   - 探测判为故障的出口不注入，指向它的规则也不注入（命中的流量照旧去落地），恢复后自动注回（route_exit_health.go）。
// 某个路由组注入后的文档过不了这台服务器的能力门（如节点端不支持规则集、出站组）或引用了入口上不存在的出站时，
// 这个路由组不注入（选它的落地照旧原链式，别的路由组不受影响），并把原因记进 notes 给后台看——不能因为选了路由组让入口节点整个停掉。
// 普通节点绑路由组仍走 nodeRoutingLayers / mergeRouting，与这里无关。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/google/uuid"

	"github.com/aegispanel/aegis/internal/module/node/model"
	"github.com/aegispanel/aegis/internal/module/node/repo"
)

// chainRouteTagPrefix 是路由组出站在入口文档里的改名前缀。
const chainRouteTagPrefix = "cr-"

// chainRouteGroup 是一个路由组的出站与已启用规则（按 sort_order / priority 排好）。
type chainRouteGroup struct {
	outbounds []model.NodeOutbound
	routes    []model.NodeRoute
	// down 是探测判为故障的出口（原 tag，route_exit_health.go）：不注入它们，指向它们的规则也不注入
	down map[string]bool
}

// chainRouteEnv 是给入口文档注入路由组要用的东西：组数据、规则集解析、这台服务器的能力门。
type chainRouteEnv struct {
	groups  map[uuid.UUID]chainRouteGroup
	resolve ruleSetResolver
	gate    func(NodeConfigDoc) string
	// outboundProto：这台服务器报了 outbound_proto_v1，能下发 vless / vmess / trojan / anytls / hysteria2 / tuic 外部落地
	outboundProto bool
}

// chainRouteGroups 读这些入口用到的路由组（只读开关打开的组；没有时不查库）。
func (s *Service) chainRouteGroups(ctx context.Context, entries map[uuid.UUID][]repo.ChainEntryRow) (map[uuid.UUID]chainRouteGroup, error) {
	var ids []uuid.UUID
	for _, rows := range entries {
		for _, r := range rows {
			if r.RouteGroupID != nil && !slices.Contains(ids, *r.RouteGroupID) {
				ids = append(ids, *r.RouteGroupID)
			}
		}
	}
	out := map[uuid.UUID]chainRouteGroup{}
	if len(ids) == 0 {
		return out, nil
	}
	outs, routes, err := s.repo.RouteGroupsEnabledRouting(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		out[id] = chainRouteGroup{}
	}
	states := s.routeExitStates(ctx)
	for _, o := range outs {
		g := out[*o.GroupID]
		g.outbounds = append(g.outbounds, o)
		if routeExitProbed(o) && states[o.ID].Down {
			if g.down == nil {
				g.down = map[string]bool{}
			}
			g.down[o.Tag] = true
		}
		out[*o.GroupID] = g
	}
	for _, r := range routes {
		g := out[*r.GroupID]
		g.routes = append(g.routes, r)
		out[*r.GroupID] = g
	}
	return out, nil
}

// chainRouteMember 是选了某个路由组的一个落地：编号与它关掉的规则键。
type chainRouteMember struct {
	code int
	off  map[string]bool
}

// chainRouteSections 把路由组翻成要注入的出站与规则，出站改名为 prefix+原名，每条规则只匹配没关掉它的落地；
// 一条规则也没注入时出站也不注入（全返回空）。
// existing 是入口文档（含链式出站与先注入的别的路由组出站）已有的出站名；
// 规则引用的出站既不是本组的、也不在 existing 里时返回错误（节点端会整份拒收）。
func chainRouteSections(g chainRouteGroup, prefix string, members []chainRouteMember, existing map[string]bool, resolve ruleSetResolver) (outs, routes []any, used map[string]RuleSetData, err error) {
	down, groupMembers, err := chainRouteDown(g)
	if err != nil {
		return nil, nil, nil, err
	}
	rename := make(map[string]string, len(g.outbounds))
	for _, o := range g.outbounds {
		if down[o.Tag] {
			continue
		}
		rename[o.Tag] = prefix + o.Tag
		if existing[rename[o.Tag]] {
			return nil, nil, nil, fmt.Errorf("入口节点已有出站 %s，与路由组出站改名后的名字相同", rename[o.Tag])
		}
	}
	ref := func(tag string) (string, error) {
		if t, ok := rename[tag]; ok {
			return t, nil
		}
		if tag == "direct" || tag == "block" || existing[tag] {
			return tag, nil
		}
		return "", fmt.Errorf("路由组引用的出站 %s 在入口节点上不存在", tag)
	}
	for _, o := range g.outbounds {
		if down[o.Tag] {
			continue
		}
		var settings map[string]any
		if err := json.Unmarshal([]byte(o.Settings), &settings); err != nil {
			return nil, nil, nil, fmt.Errorf("路由组出站 %s 的 settings 解码失败: %w", o.Tag, err)
		}
		if o.Type == outboundGroupType {
			members := make([]any, 0, len(groupMembers[o.Tag]))
			for _, tag := range groupMembers[o.Tag] {
				t, err := ref(tag)
				if err != nil {
					return nil, nil, nil, err
				}
				members = append(members, t)
			}
			settings["members"] = members
		}
		outs = append(outs, map[string]any{"tag": rename[o.Tag], "type": o.Type, "settings": settings})
	}
	used = map[string]RuleSetData{}
	for _, r := range g.routes {
		if down[r.OutboundTag] {
			continue // 出口故障：这条不注入，命中的流量照旧去落地
		}
		key := RouteRuleKey(r.OutboundTag, []byte(r.Matcher))
		var codeList []any
		for _, m := range members {
			if !m.off[key] {
				codeList = append(codeList, m.code)
			}
		}
		if len(codeList) == 0 {
			continue // 选这个路由组的落地都关掉了这条
		}
		var matcher map[string]any
		if err := json.Unmarshal([]byte(r.Matcher), &matcher); err != nil || matcher == nil {
			return nil, nil, nil, fmt.Errorf("路由组规则的 matcher 不是对象")
		}
		matcher["chain_code"] = codeList
		if err := rewriteRuleSetMatcher(matcher, resolve, used); err != nil {
			return nil, nil, nil, err
		}
		target, err := ref(r.OutboundTag)
		if err != nil {
			return nil, nil, nil, err
		}
		item := map[string]any{"outbound": target, "matcher": matcher}
		if r.AuditID != nil && *r.AuditID > 0 {
			item["audit"] = *r.AuditID
		}
		routes = append(routes, item)
	}
	if len(routes) == 0 {
		return nil, nil, nil, nil
	}
	return outs, routes, used, nil
}

// chainRouteDown 算出要跳过的出口：探测故障的，加上成员全故障的出站组（组套组时一直传到不再变）。
// 同时返回每个出站组剔除故障成员后的成员名单（原 tag）。
func chainRouteDown(g chainRouteGroup) (map[string]bool, map[string][]string, error) {
	down := make(map[string]bool, len(g.down))
	for t := range g.down {
		down[t] = true
	}
	all := map[string][]string{}
	for _, o := range g.outbounds {
		if o.Type != outboundGroupType {
			continue
		}
		var st struct {
			Members []string `json:"members"`
		}
		if err := json.Unmarshal([]byte(o.Settings), &st); err != nil {
			return nil, nil, fmt.Errorf("路由组出站组 %s 的成员解码失败: %w", o.Tag, err)
		}
		all[o.Tag] = st.Members
	}
	kept := map[string][]string{}
	for changed := true; changed; {
		changed = false
		for tag, members := range all {
			if down[tag] {
				continue
			}
			live := make([]string, 0, len(members))
			for _, m := range members {
				if !down[m] {
					live = append(live, m)
				}
			}
			kept[tag] = live
			if len(live) == 0 && len(members) > 0 {
				down[tag] = true
				changed = true
			}
		}
	}
	return down, kept, nil
}

// docOutboundTags 取文档 outbounds 里的出站名。
func docOutboundTags(cfg map[string]json.RawMessage) map[string]bool {
	var list []struct {
		Tag string `json:"tag"`
	}
	_ = json.Unmarshal(cfg["outbounds"], &list)
	out := make(map[string]bool, len(list))
	for _, o := range list {
		out[o.Tag] = true
	}
	return out
}

// mergeDocRuleSets 把注入规则用到的规则集并进文档的 rule_sets 与 RuleSets（按摘要去重、排序）。
func mergeDocRuleSets(cfg map[string]json.RawMessage, doc *NodeConfigDoc, used map[string]RuleSetData) error {
	if len(used) == 0 {
		return nil
	}
	refs := map[string]any{}
	if raw, ok := cfg["rule_sets"]; ok {
		if err := json.Unmarshal(raw, &refs); err != nil {
			return fmt.Errorf("文档的 rule_sets 不是对象: %w", err)
		}
	}
	newRefs, list := docRuleSets(used)
	for k, v := range newRefs {
		refs[k] = v
	}
	for _, d := range list {
		if !slices.ContainsFunc(doc.RuleSets, func(x RuleSetData) bool { return x.SHA256 == d.SHA256 }) {
			doc.RuleSets = append(doc.RuleSets, d)
		}
	}
	slices.SortFunc(doc.RuleSets, func(a, b RuleSetData) int {
		switch {
		case a.SHA256 < b.SHA256:
			return -1
		case a.SHA256 > b.SHA256:
			return 1
		}
		return 0
	})
	b, err := json.Marshal(refs)
	if err != nil {
		return err
	}
	cfg["rule_sets"] = b
	return nil
}

// chainRouteNotePrefix 是路由没生效时后台原因的前缀。
const chainRouteNotePrefix = "路由组没有生效，入口照旧走原链式："

// chainRouteNote 把注入失败的原因写成后台文案；规则集还在后台算时给专门的说法。
func chainRouteNote(err error) string {
	if errors.Is(err, errRuleSetPending) {
		return chainRouteNotePrefix + "geoip 网段还在后台计算，算好后自动生效"
	}
	return chainRouteNotePrefix + err.Error()
}

// chainRoutePrefix 是入口文档里第 i 个（从 0 起）注入的路由组的出站改名前缀：第一个 cr-，之后 cr2-、cr3-……
// 不同落地选不同路由组时各自的出站不重名。
func chainRoutePrefix(i int) string {
	if i == 0 {
		return chainRouteTagPrefix
	}
	return "cr" + strconv.Itoa(i+1) + "-"
}

// applyChainRoutePatch 把改组输入里的路由总开关写进 upd：打开时组里要有落地选了路由组。
func (s *Service) applyChainRoutePatch(ctx context.Context, upd *model.ChainGroup, in ChainGroupPatch) error {
	if in.RouteEnabled == nil {
		return nil
	}
	if *in.RouteEnabled && !upd.RouteEnabled {
		members, err := s.repo.ChainMembersByGroup(ctx, upd.ID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(members, func(m model.ChainMember) bool { return m.RouteGroupID != nil }) {
			return inventoryInvalid("route_enabled", "先给落地选路由组再打开")
		}
	}
	upd.RouteEnabled = *in.RouteEnabled
	return nil
}

// checkRouteGroupExists 核对成员要选的路由组存在（锁住，防同时删除）；nil 表示不选，不用查。
func (s *Service) checkRouteGroupExists(ctx context.Context, id *uuid.UUID) error {
	if id == nil {
		return nil
	}
	if err := s.repo.LockRouteGroups(ctx, []uuid.UUID{*id}); err != nil {
		return err
	}
	ids, err := s.repo.ExistingRouteGroupIDs(ctx, []uuid.UUID{*id})
	if err != nil {
		return err
	}
	if len(ids) == 0 {
		return inventoryInvalid("route_group_id", "路由组不存在")
	}
	return nil
}

func sameUUIDPtr(a, b *uuid.UUID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// chainRouteGroupIDs 是组里启用成员选的路由组（去重、按成员顺序）；组停用或总开关关着时为空。
func chainRouteGroupIDs(g ChainGroup) []uuid.UUID {
	if !g.Enabled || !g.RouteEnabled {
		return nil
	}
	var ids []uuid.UUID
	for _, m := range g.Members {
		if m.Enabled && m.RouteGroupID != nil && !slices.Contains(ids, *m.RouteGroupID) {
			ids = append(ids, *m.RouteGroupID)
		}
	}
	return ids
}

// fillChainRouteNotes 给开关开着的组填「为什么没生效」：按入口所在服务器现算一遍配置文档（与下发同一条路径）。
// 没有开着的组时不查库。
func (s *Service) fillChainRouteNotes(ctx context.Context, groups []ChainGroup) error {
	if err := s.fillChainExternalNotes(ctx, groups); err != nil {
		return err
	}
	var entries []uuid.UUID
	for _, g := range groups {
		if len(chainRouteGroupIDs(g)) > 0 {
			entries = append(entries, g.EntryNodeID)
		}
	}
	if len(entries) == 0 {
		return nil
	}
	servers, err := s.repo.EntryServerIDs(ctx, entries)
	if err != nil {
		return err
	}
	serverIDs := make([]uuid.UUID, 0, len(servers))
	for _, sid := range servers {
		serverIDs = append(serverIDs, sid)
	}
	_, skips, notes, err := s.serverConfigsBuild(ctx, serverIDs)
	if err != nil {
		return err
	}
	for i := range groups {
		g := &groups[i]
		if len(chainRouteGroupIDs(*g)) == 0 {
			continue
		}
		if sk, ok := skips[g.EntryNodeID]; ok {
			g.RouteNote = "入口节点的配置没有下发：" + sk.Reason
			continue
		}
		g.RouteNote = notes[g.EntryNodeID]
	}
	return s.fillChainRouteExits(ctx, groups)
}

// fillChainRouteExits 给开关开着的组填成员所选路由组各出口的探测状态：几个路由组里同名的出口合成一行，取最坏的状态。
func (s *Service) fillChainRouteExits(ctx context.Context, groups []ChainGroup) error {
	var ids []uuid.UUID
	for _, g := range groups {
		for _, id := range chainRouteGroupIDs(g) {
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	outs, _, err := s.repo.RouteGroupsEnabledRouting(ctx, ids)
	if err != nil {
		return err
	}
	byGroup := map[uuid.UUID][]model.NodeOutbound{}
	for _, o := range outs {
		byGroup[*o.GroupID] = append(byGroup[*o.GroupID], o)
	}
	states := s.routeExitStates(ctx)
	for i := range groups {
		g := &groups[i]
		var merged []RouteExitStatus
		for _, id := range chainRouteGroupIDs(*g) {
			merged = mergeRouteExits(merged, routeExitView(byGroup[id], states))
		}
		g.RouteExits = merged
	}
	return nil
}

// routeExitRank 是合并同名出口时的轻重：故障 > 探测中 > 正常 > 不探测。
var routeExitRank = map[string]int{"down": 3, "pending": 2, "ok": 1, "unprobed": 0}

// mergeRouteExits 把 add 并进 list：同名的留更坏的那个，新名字接在后面。
func mergeRouteExits(list, add []RouteExitStatus) []RouteExitStatus {
	for _, x := range add {
		i := slices.IndexFunc(list, func(y RouteExitStatus) bool { return y.Tag == x.Tag })
		switch {
		case i < 0:
			list = append(list, x)
		case routeExitRank[x.State] > routeExitRank[list[i].State]:
			list[i] = x
		}
	}
	return list
}

// markChainRouteUsers 在路由组的出站、规则变了或组被删时调：有链式组开着路由用这个组，就推配置纪元（入口文档跟着变）。
// 删组要在删之前调（外键会把引用置空）。
func (s *Service) markChainRouteUsers(ctx context.Context, routeGroupID uuid.UUID) error {
	n, err := s.repo.ChainGroupsRoutingVia(ctx, routeGroupID)
	if err != nil {
		return err
	}
	if n > 0 {
		s.MarkConfigChanged(ctx)
	}
	return nil
}
