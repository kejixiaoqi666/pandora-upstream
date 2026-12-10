package app

import (
	"context"
	"time"

	"github.com/google/uuid"

	nodesvc "github.com/aegispanel/aegis/internal/module/node/service"
	securitysvc "github.com/aegispanel/aegis/internal/module/security/service"
	subsvc "github.com/aegispanel/aegis/internal/module/subscription/service"
	usagesvc "github.com/aegispanel/aegis/internal/module/usage/service"
)

// guardNode 把节点防御（security 自己的）读接口与 usage 的在线使用读接口适配成防御中心要的节点侧端口，订阅换成账号这一步用 subscription 的主人查询，
// 节点名由 node 补。
type guardNode struct {
	n *nodesvc.Service
	d *securitysvc.Service
	u *usagesvc.Service
	s *subsvc.Service
}

// SourceFacts 取来源地址在节点防御层的现状；没有事件也没有生效规则的地址不返回。
func (a guardNode) SourceFacts(ctx context.Context, ips []string) ([]securitysvc.NodeSourceFacts, error) {
	v := a.d.UserDefense(ctx, ips)
	out := make([]securitysvc.NodeSourceFacts, 0, len(v.Sources))
	for _, s := range v.Sources {
		if s.Events == 0 && !s.Blocked {
			continue
		}
		f := securitysvc.NodeSourceFacts{IP: s.Source, Events: s.Events, Blocked: s.Blocked, Level: s.Level}
		if s.Risk != nil {
			f.Score = s.Risk.Score
			f.Band = string(s.Risk.Band)
		}
		if s.LastSeen != "" {
			if t, err := time.Parse(time.RFC3339, s.LastSeen); err == nil {
				f.LastSeen = &t
			}
		}
		out = append(out, f)
	}
	return out, nil
}

// Holders 反查用过这个来源地址的账号：设备键摘要 → 订阅 → 主人，同一账号的多个订阅合并。
func (a guardNode) Holders(ctx context.Context, ip string, days int) ([]securitysvc.NodeHolder, error) {
	hs, err := a.u.DeviceHolders(ctx, ip, days)
	if err != nil || len(hs) == 0 {
		return nil, err
	}
	subs := make([]uuid.UUID, 0, len(hs))
	for _, h := range hs {
		subs = append(subs, h.SubscriptionID)
	}
	owners, err := a.s.OwnersBySubscription(ctx, subs)
	if err != nil {
		return nil, err
	}
	byUser := map[uuid.UUID]*securitysvc.NodeHolder{}
	var order []uuid.UUID
	for _, h := range hs {
		uid, ok := owners[h.SubscriptionID]
		if !ok {
			continue
		}
		cur := byUser[uid]
		if cur == nil {
			cur = &securitysvc.NodeHolder{UserID: uid, First: h.First, Last: h.Last}
			byUser[uid] = cur
			order = append(order, uid)
		}
		cur.Nodes = max(cur.Nodes, h.Nodes)
		cur.Days = max(cur.Days, h.Days)
		cur.Hits += h.Hits
		if h.First.Before(cur.First) {
			cur.First = h.First
		}
		if h.Last.After(cur.Last) {
			cur.Last = h.Last
		}
	}
	out := make([]securitysvc.NodeHolder, 0, len(order))
	for _, uid := range order {
		out = append(out, *byUser[uid])
	}
	return out, nil
}

// Usage 取账号（所有订阅合起来）近 days 天在节点上的使用。
func (a guardNode) Usage(ctx context.Context, userID uuid.UUID, days int) (securitysvc.NodeUsage, error) {
	us, err := a.s.ByUser(ctx, userID)
	if err != nil {
		return securitysvc.NodeUsage{}, err
	}
	ids := make([]uuid.UUID, 0, len(us.Subscriptions))
	for _, s := range us.Subscriptions {
		ids = append(ids, s.ID)
	}
	u, err := a.u.AccountUsage(ctx, ids, days)
	if err != nil {
		return securitysvc.NodeUsage{}, err
	}
	nodeIDs := make([]uuid.UUID, len(u.Nodes))
	for i, n := range u.Nodes {
		nodeIDs[i] = n.NodeID
	}
	labels, err := a.n.NodeLabels(ctx, nodeIDs)
	if err != nil {
		return securitysvc.NodeUsage{}, err
	}
	out := securitysvc.NodeUsage{Days: make([]securitysvc.NodeUsageDay, 0, len(u.Days)), Nodes: make([]securitysvc.NodeUsageNode, 0, len(u.Nodes))}
	for _, d := range u.Days {
		out.Days = append(out.Days, securitysvc.NodeUsageDay{Day: d.Day.Format("2006-01-02"), Devices: d.Devices, Nodes: d.Nodes, Bytes: d.Bytes})
	}
	for _, n := range u.Nodes {
		l, ok := labels[n.NodeID]
		if !ok {
			continue // 节点行已不在（与原来连 nodes 表时同口径）
		}
		out.Nodes = append(out.Nodes, securitysvc.NodeUsageNode{NodeID: n.NodeID, Name: l.Name, Devices: n.Devices, Days: n.Days, Last: n.Last, Bytes: n.Bytes})
	}
	return out, nil
}

// RuleFacts 把按订阅算的节点侧事实换成按账号，同一账号多个订阅取最大值。
func (a guardNode) RuleFacts(ctx context.Context) (map[uuid.UUID]securitysvc.NodeRuleFact, error) {
	srcs, err := a.d.ScannerSources(ctx)
	if err != nil {
		return nil, err
	}
	suppressedSubs := a.d.LastSuppressedScannerSubs()
	f, err := a.u.RuleFacts(ctx, srcs)
	if err != nil {
		return nil, err
	}
	seen := map[uuid.UUID]struct{}{}
	for id := range f.DeviceDays {
		seen[id] = struct{}{}
	}
	for id := range f.SharedWith {
		seen[id] = struct{}{}
	}
	for id := range f.Scanner {
		seen[id] = struct{}{}
	}
	for id := range suppressedSubs {
		seen[id] = struct{}{}
	}
	out := map[uuid.UUID]securitysvc.NodeRuleFact{}
	if len(seen) == 0 {
		return out, nil
	}
	subs := make([]uuid.UUID, 0, len(seen))
	for id := range seen {
		subs = append(subs, id)
	}
	owners := map[uuid.UUID]uuid.UUID{}
	for i := 0; i < len(subs); i += ownersBatch { // OwnersBySubscription 每批不超过 5000
		end := min(i+ownersBatch, len(subs))
		part, err := a.s.OwnersBySubscription(ctx, subs[i:end])
		if err != nil {
			return nil, err
		}
		for k, v := range part {
			owners[k] = v
		}
	}
	for _, sub := range subs {
		uid, ok := owners[sub]
		if !ok {
			continue
		}
		cur := out[uid]
		cur.DeviceDays = max(cur.DeviceDays, f.DeviceDays[sub])
		cur.MaxDevices = max(cur.MaxDevices, f.MaxDevices[sub])
		cur.CleanResMobNets = max(cur.CleanResMobNets, f.MaxDevices[sub])
		cur.SharedWith = max(cur.SharedWith, f.SharedWith[sub])
		cur.ScannerSuppressedCount += suppressedSubs[sub]
		if f.SuppressedShared > 0 && cur.ScannerSuppressedCount == 0 && f.SharedWith[sub] >= 2 {
			cur.ScannerSuppressedCount = 1
		}
		if sc, ok := f.Scanner[sub]; ok && sc.Events > cur.ScannerEvents {
			cur.ScannerEvents = sc.Events
			cur.ScannerScenarios = sc.Scenarios
		}
		out[uid] = cur
	}
	return out, nil
}

const ownersBatch = 5000

// guardSources 把用户端登录、注册成功告诉防御中心，记来源的归类结果（只存运营商号、国家等，不存 IP）。
type guardSources struct{ g *securitysvc.Service }

// NoteLogin 记一次用户端登录。
func (a guardSources) NoteLogin(ctx context.Context, userID uuid.UUID) {
	a.g.NoteAccountSource(ctx, userID, false)
}

// NoteRegistration 记一次注册。
func (a guardSources) NoteRegistration(ctx context.Context, userID uuid.UUID) {
	a.g.NoteAccountSource(ctx, userID, true)
}
