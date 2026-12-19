package service

// 名单。

import (
	"context"
	"slices"
	"strings"

	"github.com/google/uuid"

	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
)

// Rosters 一次算出这些服务器上每个该跑的节点（repo.ServedOnServerCond）的完整名单：服务器 id → 名单（按节点 id 升序）。
// 会话层在名单纪元变了、节点新建流时调；一批服务器共用一次查询，同一内容的名单只编码一次。
// 不存在或已删除的服务器不在结果里；存在但没有该跑节点的服务器对应空切片（节点端停掉全部入站）。
//
// 一轮固定 8 次读（与服务器、节点、订阅个数无关）：该跑的节点与池、链路节点判定、池的用户组名单、可服务的订阅、
// active 账号与组、套餐版本（catalog 内 3 条：版本、权益、配额）、版本绑池，另读一次设备限制策略；
// strict 模式再读一次 Redis 里周期任务算好的超限集合（不扫在线表）。然后在内存里按池分发。
// 名单只取决于节点所在的池（节点自身条件已在 ServedOnServerCond 里），所以按池算一次、同池的节点共用
// 同一个 Users 切片与版本（只读，调用方不得修改）。
func (s *Service) Rosters(ctx context.Context, serverIDs []uuid.UUID) (map[uuid.UUID][]NodeRoster, error) {
	out := make(map[uuid.UUID][]NodeRoster, len(serverIDs))
	if len(serverIDs) == 0 {
		return out, nil
	}
	if s.subs == nil || s.users == nil || s.versions == nil || s.catalog == nil {
		return nil, errDeliveryPortMissing
	}
	ids := slices.Clone(serverIDs)
	slices.SortFunc(ids, compareUUID)
	ids = slices.Compact(ids)
	rows, err := s.repo.ServedNodes(ctx, ids)
	if err != nil {
		return nil, err
	}
	var pools []uuid.UUID
	for _, r := range rows {
		if r.NodeID != nil {
			pools = append(pools, r.PoolIDs...)
		}
	}
	slices.SortFunc(pools, compareUUID)
	pools = slices.Compact(pools)
	// 独立节点授权：绑在授权上的那一份订阅并进这个节点的名单（池名单之外的补充），授权不看池与用户组
	var servedNodes []uuid.UUID
	for _, r := range rows {
		if r.NodeID != nil {
			servedNodes = append(servedNodes, *r.NodeID)
		}
	}
	grants, err := s.activeGrantsByNodes(ctx, servedNodes)
	if err != nil {
		return nil, err
	}
	// 节点一个池都不在时也要算订阅名单项，否则授权的那份订阅进不了名单
	byPool, entries, graceOff, err := s.poolRosters(ctx, pools, len(grants) > 0)
	if err != nil {
		return nil, err
	}
	// 入口链式组的内部链路节点：名单只有一个服务账号，不看池与订阅（chain_link.go）
	linkIDs, err := s.repo.ChainLinkNodeIDs(ctx, servedNodes)
	if err != nil {
		return nil, err
	}
	linkSet := make(map[uuid.UUID]bool, len(linkIDs))
	for _, id := range linkIDs {
		linkSet[id] = true
	}
	empty := poolRoster{users: []RosterUser{}, version: rosterVersion(nil)}
	// 属于多个池的节点，名单是这些池名单的并集；同一组池的节点共用一份合并结果
	merged := make(map[string]poolRoster)
	// 涉事服务器上的节点去掉旧凭据宽限项；同一台服务器上名单相同的节点共用一份去掉后的结果
	type offKey struct {
		server  uuid.UUID
		version string
	}
	filtered := make(map[offKey]poolRoster)
	for _, r := range rows {
		list, ok := out[r.ServerID]
		if !ok {
			list = []NodeRoster{}
		}
		if r.NodeID != nil {
			pr := nodePoolRoster(r.PoolIDs, byPool, empty, merged)
			if linkSet[*r.NodeID] {
				lr, err := chainLinkRoster(s.psk, *r.NodeID)
				if err != nil {
					return nil, err
				}
				pr = lr
			}
			users, version := pr.users, pr.version
			if g := grants[*r.NodeID]; len(g) > 0 && !linkSet[*r.NodeID] {
				users, version = withGrantedUsers(pr, g, entries)
			}
			if off := graceOff[r.ServerID]; len(off) > 0 && !linkSet[*r.NodeID] {
				k := offKey{r.ServerID, version}
				f, ok := filtered[k]
				if !ok {
					f.users, f.version = withoutUIDs(users, version, off)
					filtered[k] = f
				}
				users, version = f.users, f.version
			}
			list = append(list, NodeRoster{NodeID: *r.NodeID, Version: version, Users: users})
		}
		out[r.ServerID] = list
	}
	for id, list := range out {
		slices.SortFunc(list, func(a, b NodeRoster) int { return compareUUID(a.NodeID, b.NodeID) })
		out[id] = list
	}
	return out, nil
}

// poolRoster 是一个池的名单与版本（同池的节点共用）。
type poolRoster struct {
	users   []RosterUser
	version string
}

// poolRosters 按池算名单：订阅侧可服务、主人账号 active、套餐版本绑了这个池、池的用户组限定放行（poolAdmits）；
// 主人是管理员的订阅（sub.Admin）例外，进每一个池。
// 每个池都有结果（没人可放行的是空名单）；pools 为空且不要授权名单项（withEntries 为假）时不查库。strict 模式下跨节点去重后超限的订阅整条不下发
// （设备数字段两种模式照样下发，节点端各自限）。第二个返回值是订阅 id → 名单项（独立节点授权并名单时用）。
// 订阅有旧凭据宽限（sub.Grace）时，它和主凭据一起进名单，用自己的用户号、同样的限额；第三个返回值是
// 服务器 id → 不能发给它的宽限用户号（按服务器换身份时选中的涉事服务器）。
func (s *Service) poolRosters(ctx context.Context, pools []uuid.UUID, withEntries bool) (map[uuid.UUID]poolRoster, map[uuid.UUID][]RosterUser, map[uuid.UUID]map[int64]bool, error) {
	out := make(map[uuid.UUID]poolRoster, len(pools))
	if len(pools) == 0 && !withEntries {
		return out, nil, nil, nil
	}
	poolGroups, err := s.repo.PoolUserGroupIDs(ctx, pools)
	if err != nil {
		return nil, nil, nil, err
	}
	subs, err := s.subs.ServingSubscriptions(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	userIDs := make([]uuid.UUID, 0, len(subs))
	seenUsers := make(map[uuid.UUID]struct{}, len(subs))
	versionIDs := make([]uuid.UUID, 0, 16)
	seenVersions := make(map[uuid.UUID]struct{}, 16)
	for _, sub := range subs {
		if _, ok := seenUsers[sub.UserID]; !ok {
			seenUsers[sub.UserID] = struct{}{}
			userIDs = append(userIDs, sub.UserID)
		}
		if _, ok := seenVersions[sub.PlanVersionID]; !ok {
			seenVersions[sub.PlanVersionID] = struct{}{}
			versionIDs = append(versionIDs, sub.PlanVersionID)
		}
	}

	groups, err := s.users.ActiveUserGroups(ctx, userIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	versions, err := s.versions.VersionsByIDs(ctx, versionIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	// 订阅按版本找到所属套餐，再取套餐绑的池
	var planIDs []uuid.UUID
	for _, v := range versions {
		planIDs = append(planIDs, v.PlanID)
	}
	slices.SortFunc(planIDs, compareUUID)
	planIDs = slices.Compact(planIDs)
	planPools, err := s.catalog.PlanPools(ctx, planIDs)
	if err != nil {
		return nil, nil, nil, err
	}
	// strict：周期任务算好的超限订阅不进任何池的名单（devices.go）；loose 或集合缺失时为 nil
	excluded := s.strictExcluded(ctx)

	wanted := make(map[uuid.UUID]bool, len(pools))
	for _, p := range pools {
		wanted[p] = true
	}
	users := make(map[uuid.UUID][]RosterUser, len(pools))
	// entries 是每份可服务订阅（账号 active、没被 strict 排除）的名单项（含宽限项），按订阅 id，仅在存在独立节点授权时才构建
	var entries map[uuid.UUID][]RosterUser
	if withEntries {
		entries = make(map[uuid.UUID][]RosterUser, len(subs))
	}
	var graceOff map[uuid.UUID]map[int64]bool
	// items 是一份订阅的名单项：主凭据，有宽限时再加一项旧凭据，并记下哪些服务器不发它
	items := func(sub subsvc.ServingSubscription, u RosterUser) []RosterUser {
		if sub.Grace == nil {
			return []RosterUser{u}
		}
		g := u
		g.UID, g.UUID = sub.Grace.NodeUID, sub.Grace.ProxyUUID
		for _, sid := range sub.Grace.Excluded {
			if graceOff == nil {
				graceOff = make(map[uuid.UUID]map[int64]bool)
			}
			if graceOff[sid] == nil {
				graceOff[sid] = make(map[int64]bool)
			}
			graceOff[sid][g.UID] = true
		}
		return []RosterUser{u, g}
	}
	// subs 已按 NodeUID 升序，没有宽限项时追加后每个池的名单天然有序
	for _, sub := range subs {
		if excluded[sub.ID] {
			continue
		}
		group, active := groups[sub.UserID]
		if !active {
			continue
		}
		if sub.Admin {
			// 管理员的订阅进每一个池：不看套餐绑池、池的用户组限定，也不套用套餐版本的限速、设备数与连接数上限（只认订阅上的设备数覆盖）
			us := items(sub, RosterUser{UID: sub.NodeUID, UUID: sub.ProxyUUID, DeviceLimit: adminDeviceLimit(sub.DeviceLimit)})
			if withEntries {
				entries[sub.ID] = us
			}
			for _, p := range pools {
				users[p] = append(users[p], us...)
			}
			continue
		}
		v, ok := versions[sub.PlanVersionID]
		if !ok {
			continue
		}
		speed, devices := rosterLimits(sub.DeviceLimit, v)
		if sub.ThrottleOverride != nil {
			// 后台在这一份上设的限速覆盖压过版本（0 = 不限速）
			speed = clampUint32(*sub.ThrottleOverride)
		}
		u := RosterUser{UID: sub.NodeUID, UUID: sub.ProxyUUID, SpeedLimitKbps: speed, DeviceLimit: devices}
		if v.MaxConns != nil {
			// 连接数上限只来自套餐版本（没有订阅级覆盖），管理员订阅不套（同限速）
			u.ConnLimit = clampUint32(*v.MaxConns)
		}
		us := items(sub, u)
		if withEntries {
			entries[sub.ID] = us
		}
		if sub.GrantOnly {
			// 订阅已过期、只因独立节点授权在名单里：只并进授权节点（withGrantedUsers），不进套餐绑的池
			continue
		}
		for _, p := range planPools[v.PlanID] {
			if wanted[p] && poolAdmits(poolGroups[p], group) {
				users[p] = append(users[p], us...)
			}
		}
	}
	for _, p := range pools {
		list := users[p]
		if list == nil {
			list = []RosterUser{}
		}
		// subs 按 NodeUID 升序，没有宽限项时已经有序；仅在无序时重排
		if !slices.IsSortedFunc(list, compareRosterUser) {
			slices.SortFunc(list, compareRosterUser)
		}
		out[p] = poolRoster{users: list, version: rosterVersion(list)}
	}
	return out, entries, graceOff, nil
}

// withGrantedUsers 在池名单之外并上这个节点授权绑定的那几份订阅（只并可服务的：不在 entries 里的就是到期、停用、流量用完，节点对它暂停），
// 去重、保持按 UID 升序，重算版本。池名单的切片被同池节点共用，这里复制后再改，不动它。
func withGrantedUsers(pr poolRoster, granted []uuid.UUID, entries map[uuid.UUID][]RosterUser) ([]RosterUser, string) {
	have := make(map[int64]bool, len(pr.users))
	for _, u := range pr.users {
		have[u.UID] = true
	}
	merged := slices.Clone(pr.users)
	for _, subID := range granted {
		for _, u := range entries[subID] {
			if !have[u.UID] {
				have[u.UID] = true
				merged = append(merged, u)
			}
		}
	}
	if len(merged) == len(pr.users) {
		return pr.users, pr.version
	}
	slices.SortFunc(merged, compareRosterUser)
	return merged, rosterVersion(merged)
}

// withoutUIDs 去掉名单里 off 中的用户号并重算版本；一个都不在时原样返回（不复制）。
func withoutUIDs(users []RosterUser, version string, off map[int64]bool) ([]RosterUser, string) {
	if !slices.ContainsFunc(users, func(u RosterUser) bool { return off[u.UID] }) {
		return users, version
	}
	kept := slices.DeleteFunc(slices.Clone(users), func(u RosterUser) bool { return off[u.UID] })
	return kept, rosterVersion(kept)
}

// adminDeviceLimit 是管理员订阅的设备数：只认订阅上的覆盖，没有就不限（0）。
func adminDeviceLimit(subDeviceLimit *int) uint32 {
	if subDeviceLimit == nil {
		return 0
	}
	return clampUint32(*subDeviceLimit)
}

// UsersChanged 实现 identity 的 RosterNotifier：账号状态或用户组变了（已在提交后调用），推进名单纪元。
func (s *Service) UsersChanged(ctx context.Context, _ []uuid.UUID) {
	s.bump(ctx, UsersEpochKey, "users")
}

// nodePoolRoster 取节点的池名单：没有池是空名单，一个池直接用它的名单（切片共用、只读），
// 多个池按 UID 去重合并（用户在每个池里的名单项一致）；merged 按池组合缓存合并结果。
func nodePoolRoster(poolIDs []uuid.UUID, byPool map[uuid.UUID]poolRoster, empty poolRoster, merged map[string]poolRoster) poolRoster {
	switch len(poolIDs) {
	case 0:
		return empty
	case 1:
		return byPool[poolIDs[0]]
	}
	var key strings.Builder
	for _, id := range poolIDs {
		key.WriteString(id.String())
		key.WriteByte(',')
	}
	if pr, ok := merged[key.String()]; ok {
		return pr
	}
	seen := make(map[int64]bool)
	var users []RosterUser
	for _, id := range poolIDs {
		for _, u := range byPool[id].users {
			if !seen[u.UID] {
				seen[u.UID] = true
				users = append(users, u)
			}
		}
	}
	if users == nil {
		users = []RosterUser{}
	}
	slices.SortFunc(users, compareRosterUser)
	pr := poolRoster{users: users, version: rosterVersion(users)}
	merged[key.String()] = pr
	return pr
}
