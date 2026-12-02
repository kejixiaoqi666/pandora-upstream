package service

import (
	"context"
	"encoding/hex"
	"sort"
	"time"

	auditsvc "github.com/aegispanel/aegis/internal/module/audit/service"
	"github.com/aegispanel/aegis/internal/module/identity/repo"
	"github.com/google/uuid"
)

// 关联团伙（2026-11-10 第 3 批 d，对照订阅网关的团伙识别）：把近 90 天里有关联的账号连成一伙，连线只有两种——
//   - 同注册 IP：在同一个来源 IP 上注册（audit 的 user.registered）；
//   - 同设备同 IP：用户端上报的设备特征相同且来自同一个来源 IP（user_device_probes）。
// 连线可以传递（A 与 B 同注册 IP、B 与 C 同设备同 IP，则 A、B、C 一伙）。共用出口（同一 IP 上注册或出现过
// SharedEgressRegistrations 个以上账号）不连线，免得 CDN、公司、移动网络出口把陌生人连成一大伙。
// 只是线索，不改风险等级、不自动处置；处置走风控聚类的停用或防御中心的案件。

const (
	RingWindow = 90 * 24 * time.Hour
	// RingListMax 是最多列出的团伙数；RingMembersMax 是每伙最多列出的成员数（人数照实给）
	RingListMax    = 100
	RingMembersMax = 40
	// ringProbeScanMax 是一次最多读的设备特征行数
	ringProbeScanMax = 50000
)

// 连线类型
const (
	RingLinkSignupIP = "signup_ip"
	RingLinkDeviceIP = "device_ip"
)

// RingLink 是一条把几个账号连起来的依据。
type RingLink struct {
	Kind     string
	IP       string
	Device   string // 只有 device_ip 有
	Accounts int
}

// RingMember 是团伙里的一个账号。
type RingMember struct {
	UserID       uuid.UUID
	Email        string
	Status       string
	RegisteredAt time.Time
}

// Ring 是一伙账号。
type Ring struct {
	Size     int
	LastSeen time.Time
	Members  []RingMember
	Links    []RingLink
}

// RingReport 是关联团伙的结果。
type RingReport struct {
	Since time.Time
	// Total 是团伙总数（Items 最多 RingListMax 个）；Accounts 是落在团伙里的账号数
	Total    int
	Accounts int
	Items    []Ring
	// SharedSkipped 是因共用出口没参与连线的 IP 数
	SharedSkipped int
	// Capped 为真表示注册记录或设备特征读到了上限，只看了最新的那些
	Capped bool
}

// ringProbe 是纯函数用的设备特征（IP 已解封）。
type ringProbe struct {
	UserID uuid.UUID
	Device string
	IPKey  string // ip_hash 的 hex，连线用
	IP     string
	LastAt time.Time
}

type ringEdgeGroup struct {
	link  RingLink
	users []uuid.UUID
	last  time.Time
}

// ringGroups 把注册记录与设备特征分成连线组（每组 ≥2 个账号，共用出口除外），返回组与被跳过的共用出口 IP 数。
func ringGroups(regs []auditsvc.Registration, probes []ringProbe) ([]ringEdgeGroup, int) {
	shared := map[string]bool{}
	var groups []ringEdgeGroup

	bySignup := map[string]*ringEdgeGroup{}
	var signupOrder []string
	for _, r := range regs {
		if r.IP == "" {
			continue
		}
		if r.SameIP >= auditsvc.SharedEgressRegistrations {
			shared["s:"+r.IP] = true
			continue
		}
		g := bySignup[r.IP]
		if g == nil {
			g = &ringEdgeGroup{link: RingLink{Kind: RingLinkSignupIP, IP: r.IP}}
			bySignup[r.IP] = g
			signupOrder = append(signupOrder, r.IP)
		}
		if !containsID(g.users, r.UserID) {
			g.users = append(g.users, r.UserID)
		}
		if r.At.After(g.last) {
			g.last = r.At
		}
	}
	for _, ip := range signupOrder {
		if g := bySignup[ip]; len(g.users) >= 2 {
			g.link.Accounts = len(g.users)
			groups = append(groups, *g)
		}
	}

	// 一个 IP 上出现的不同账号数（不分设备）达到阈值就是共用出口
	ipUsers := map[string]map[uuid.UUID]bool{}
	for _, p := range probes {
		if ipUsers[p.IPKey] == nil {
			ipUsers[p.IPKey] = map[uuid.UUID]bool{}
		}
		ipUsers[p.IPKey][p.UserID] = true
	}
	byDevice := map[string]*ringEdgeGroup{}
	var deviceOrder []string
	for _, p := range probes {
		if len(ipUsers[p.IPKey]) >= auditsvc.SharedEgressRegistrations {
			shared["d:"+p.IPKey] = true
			continue
		}
		k := p.Device + "\x00" + p.IPKey
		g := byDevice[k]
		if g == nil {
			g = &ringEdgeGroup{link: RingLink{Kind: RingLinkDeviceIP, IP: p.IP, Device: p.Device}}
			byDevice[k] = g
			deviceOrder = append(deviceOrder, k)
		}
		if !containsID(g.users, p.UserID) {
			g.users = append(g.users, p.UserID)
		}
		if p.LastAt.After(g.last) {
			g.last = p.LastAt
		}
	}
	for _, k := range deviceOrder {
		if g := byDevice[k]; len(g.users) >= 2 {
			g.link.Accounts = len(g.users)
			groups = append(groups, *g)
		}
	}
	return groups, len(shared)
}

func containsID(ids []uuid.UUID, id uuid.UUID) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// ringsOf 用并查集把连线组合并成团伙：人多的在前，同人数按最近出现新的在前。成员只给 id（邮箱等由调用方补）。
func ringsOf(groups []ringEdgeGroup) []Ring {
	parent := map[uuid.UUID]uuid.UUID{}
	var find func(uuid.UUID) uuid.UUID
	find = func(x uuid.UUID) uuid.UUID {
		if parent[x] != x {
			parent[x] = find(parent[x])
		}
		return parent[x]
	}
	var order []uuid.UUID
	for _, g := range groups {
		for _, u := range g.users {
			if _, ok := parent[u]; !ok {
				parent[u] = u
				order = append(order, u)
			}
		}
		for _, u := range g.users[1:] {
			a, b := find(g.users[0]), find(u)
			if a != b {
				parent[b] = a
			}
		}
	}
	byRoot := map[uuid.UUID]*Ring{}
	var roots []uuid.UUID
	for _, u := range order {
		r := find(u)
		if byRoot[r] == nil {
			byRoot[r] = &Ring{}
			roots = append(roots, r)
		}
		byRoot[r].Members = append(byRoot[r].Members, RingMember{UserID: u})
	}
	for _, g := range groups {
		ring := byRoot[find(g.users[0])]
		ring.Links = append(ring.Links, g.link)
		if g.last.After(ring.LastSeen) {
			ring.LastSeen = g.last
		}
	}
	out := make([]Ring, 0, len(roots))
	for _, r := range roots {
		ring := byRoot[r]
		ring.Size = len(ring.Members)
		sort.SliceStable(ring.Links, func(i, j int) bool { return ring.Links[i].Accounts > ring.Links[j].Accounts })
		out = append(out, *ring)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Size != out[j].Size {
			return out[i].Size > out[j].Size
		}
		return out[i].LastSeen.After(out[j].LastSeen)
	})
	return out
}

// Rings 返回近 90 天的关联团伙（只读，不写审计：同访问日志与风控聚类）。
func (s *Service) Rings(ctx context.Context) (RingReport, error) {
	if _, err := principal(ctx); err != nil {
		return RingReport{}, err
	}
	since := s.now().Add(-RingWindow)
	regs, err := s.ops.Registrations(ctx, since)
	if err != nil {
		return RingReport{}, err
	}
	rows, err := s.repo.DeviceProbesSince(ctx, since, ringProbeScanMax)
	if err != nil {
		return RingReport{}, err
	}
	probes, err := s.openProbes(rows)
	if err != nil {
		return RingReport{}, err
	}
	groups, shared := ringGroups(regs, probes)
	rings := ringsOf(groups)
	rep := RingReport{
		Since: since, Total: len(rings), SharedSkipped: shared, Items: []Ring{},
		Capped: len(regs) >= auditsvc.RegistrationScanMax || len(rows) >= ringProbeScanMax,
	}
	for _, r := range rings {
		rep.Accounts += r.Size
	}
	if len(rings) > RingListMax {
		rings = rings[:RingListMax]
	}
	regAt := map[uuid.UUID]time.Time{}
	for _, r := range regs {
		if t, ok := regAt[r.UserID]; !ok || r.At.Before(t) {
			regAt[r.UserID] = r.At
		}
	}
	var ids []uuid.UUID
	for i := range rings {
		if len(rings[i].Members) > RingMembersMax {
			rings[i].Members = rings[i].Members[:RingMembersMax]
		}
		for _, m := range rings[i].Members {
			ids = append(ids, m.UserID)
		}
	}
	if len(ids) > 0 {
		users, err := s.repo.UsersByIDs(ctx, ids)
		if err != nil {
			return RingReport{}, err
		}
		type who struct {
			email, status string
			created       time.Time
		}
		byID := make(map[uuid.UUID]who, len(users))
		for _, u := range users {
			byID[u.ID] = who{u.Email, u.Status, u.CreatedAt}
		}
		for i := range rings {
			for j := range rings[i].Members {
				m := &rings[i].Members[j]
				w := byID[m.UserID]
				m.Email, m.Status, m.RegisteredAt = w.email, w.status, w.created
				if t, ok := regAt[m.UserID]; ok {
					m.RegisteredAt = t
				}
			}
		}
	}
	rep.Items = rings
	return rep, nil
}

// openProbes 解封设备特征里的来源 IP（解不开的行 IP 为空，仍按哈希连线）。
func (s *Service) openProbes(rows []repo.DeviceProbeRow) ([]ringProbe, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	sealer, err := s.keys.Sealer()
	if err != nil {
		return nil, err
	}
	out := make([]ringProbe, 0, len(rows))
	for _, r := range rows {
		ip := ""
		if plain, err := sealer.Open(r.IPEnc, deviceProbeAAD); err == nil {
			ip = string(plain)
		}
		out = append(out, ringProbe{UserID: r.UserID, Device: r.Device, IPKey: hex.EncodeToString(r.IPHash), IP: ip, LastAt: r.LastAt})
	}
	return out, nil
}
