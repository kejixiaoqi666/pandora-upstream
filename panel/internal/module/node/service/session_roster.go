package service

// 会话的下发状态：配置与名单的对齐、增量与全量的选择、名单成员判定。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"sort"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
)

// rosterState 是一个节点的名单下发状态。
type rosterState struct {
	// latestVersion 是节点在收完已排队消息后会有的版本（Hello 报告的、或最近排上的）；空 = 不确定，下次一律发全量
	latestVersion string
	// latest 是 latestVersion 对应的名单（Hello 报告、还没算过时为 nil）
	latest *NodeRoster
	// sent 是最近真正发出去（出队）或 Hello 时已一致的名单：名单成员判定与增量的起点按它
	sent *NodeRoster
	// prevSent 是 sent 之前真正发出去的那一版（只留一版）：刚被移出名单的用户，移出前用的流量照样计费
	prevSent *NodeRoster
	// removed 是最近从发出的名单里移出的 uid → 移出时刻：名单短时间内连换两版（strict 设备限制、批量改动）时
	// 只看两版会把刚移出用户的最后一段上报记成名单外，所以另按时间留 removedGrace（两个上报周期）
	removed map[int64]time.Time
	// confirmed 是节点确认在用的版本（Hello 报告或 UsersAck ok）；增量只在 confirmed == sent.Version 时发
	confirmed string
	// needFull 为真：节点端的名单已丢（节点被配置拿掉，或加进配置时节点端还没有它），在一份全量于节点已在
	// 已发配置里时真正出队之前，confirmed 一直为空、ok 回执不写它，名单怎么变都只排全量（见 realignRostersLocked）
	needFull bool
	// sentAt 只用于诊断：最近不同版本名单出队的时间；重发不清掉等待起点（节点端丢了名单时由 awaitFull 清掉）。
	sentAt time.Time
	// 因 UsersAck 失败而强制重发全量（forceFullLocked）的状态：
	// forceWanted：有一次失败还没用全量回应；排上这个节点的任何一份全量（强制的或新版本的）都清掉它
	// lastForced：最近一次强制重发的时刻；forceGap：下一次强制重发离 lastForced 至少隔多久（0 = 不用等），
	// 从 ForcedFullGap 起每次强制重发后翻倍，封顶 ForcedFullMax，成功回执复位为 0
	// forcePending：有一个延后的定时器在等
	forceWanted  bool
	lastForced   time.Time
	forceGap     time.Duration
	forcePending bool
}

// shiftSent 记下真正发出去的一版名单（全量或增量都算）：版本变了才把当前的挪成上一版，并把这次移出的 uid
// 记进 removed（重新加回的删掉，过了 grace 的清掉）；同一版重发（如回执失败后的全量）不挪，免得把真正的上一版挤掉。
func (st *rosterState) shiftSent(r *NodeRoster, now time.Time, grace time.Duration) {
	if st.sent == nil || st.sent.Version != r.Version || st.sentAt.IsZero() {
		st.sentAt = now
	}
	if st.sent != nil && st.sent.Version != r.Version {
		st.prevSent = st.sent
		st.noteRemoved(st.sent, r, now, grace)
	}
	st.sent = r
}

// noteRemoved 按 UID 升序归并 old 与 cur：只在 old 里的记移出时刻，在 cur 里的从 removed 删掉；再清掉过期的。
func (st *rosterState) noteRemoved(old, cur *NodeRoster, now time.Time, grace time.Duration) {
	a, b := old.Users, cur.Users
	i, j := 0, 0
	for i < len(a) {
		switch {
		case j < len(b) && b[j].UID < a[i].UID:
			delete(st.removed, b[j].UID)
			j++
		case j < len(b) && b[j].UID == a[i].UID:
			delete(st.removed, b[j].UID)
			i++
			j++
		default:
			if st.removed == nil {
				st.removed = map[int64]time.Time{}
			}
			st.removed[a[i].UID] = now
			i++
		}
	}
	for ; j < len(b); j++ {
		delete(st.removed, b[j].UID)
	}
	for uid, at := range st.removed {
		if now.Sub(at) > grace {
			delete(st.removed, uid)
		}
	}
}

// removedGrace 是刚移出名单的 uid 仍算名单内的时长：两个上报周期，覆盖移出前最后一份上报的在途与重发。
func (s *Session) removedGrace() time.Duration { return 2 * s.m.opt.PushInterval }

// rosterHas 报告按 UID 升序的名单里有没有 uid。
func rosterHas(r *NodeRoster, uid int64) bool {
	if r == nil {
		return false
	}
	users := r.Users
	i := sort.Search(len(users), func(k int) bool { return users[k].UID >= uid })
	return i < len(users) && users[i].UID == uid
}

// configReleaseID 是一份全量配置的内容哈希：按给定顺序（节点 id 升序）拼「节点 id:摘要」。
func configReleaseID(sorted []NodeConfigDoc) string {
	h := sha256.New()
	for _, d := range sorted {
		h.Write([]byte(d.NodeID.String()))
		h.Write([]byte{':'})
		h.Write([]byte(d.SHA256))
		h.Write([]byte{'\n'})
	}
	return "r1-" + hex.EncodeToString(h.Sum(nil))
}

// applyConfig 收一次配置计算的结果：与节点（将）有的配置有任一不同就排一份全量，否则不发。
// 序号不比上次大的结果直接丢掉（见 session.go 文件头）。
func (s *Session) applyConfig(seq uint64, docs []NodeConfigDoc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq <= s.cfgSeq || !s.acceptingLocked() {
		return
	}
	s.cfgSeq = seq
	docs, ok := s.heldDocsLocked(docs)
	if !ok {
		return
	}
	want := make(map[uuid.UUID]string, len(docs))
	for _, d := range docs {
		want[d.NodeID] = d.SHA256
	}
	// 与节点（将）有的一致时也记：重连后 Hello 报的就是这一份，之后有节点暂缓才有完整文档可沿用
	s.m.rememberDocs(s.serverID, docs)
	if maps.Equal(want, s.cfgWant) {
		return
	}
	previous := s.cfgWant
	s.cfgWant = want
	sorted := slices.Clone(docs)
	slices.SortFunc(sorted, func(a, b NodeConfigDoc) int { return sessionCmpID(a.NodeID, b.NodeID) })
	s.putConfigLocked(Outbound{Kind: OutConfig, Config: ServerConfigOut{ReleaseID: configReleaseID(sorted), Nodes: sorted}},
		maps.Clone(want))
	s.realignRostersLocked(previous, want)
}

// heldDocsLocked 处理暂缓的节点（规则集要的数据还没备好，文档里只有 Hold）：只有它保留上一份完整文档，别的节点照新的全量增删改。
// 先看这条会话里节点端（将）有什么（cfgWant：Hello 报的加本会话排过的），再找文档：
//   - 节点端没有它的配置：这一份里不带它，等数据备好再上线（不拿缓存的文档把新机器上没在跑的节点拉起来）。
//   - 节点端的摘要与这个进程给这台服务器排过的那份相同：沿用那一份（节点照旧跑，回执与重装都按那份）。
//   - 否则（面板重启后没有文档、缓存已淘汰、重连后节点端报的是另一版）：重现不出节点端那份，带别的版本会把它换掉、
//     不带又会让节点端停掉它，只能整台这一轮不发（ok=false），节点照旧跑现有配置；数据备好后会再重算一轮。
func (s *Session) heldDocsLocked(docs []NodeConfigDoc) ([]NodeConfigDoc, bool) {
	if !slices.ContainsFunc(docs, func(d NodeConfigDoc) bool { return d.Hold }) {
		return docs, true
	}
	last := s.m.lastDocsOf(s.serverID)
	out := make([]NodeConfigDoc, 0, len(docs))
	for _, d := range docs {
		if !d.Hold {
			out = append(out, d)
			continue
		}
		running, ok := s.cfgWant[d.NodeID]
		if !ok {
			continue
		}
		if prev, ok := last[d.NodeID]; ok && prev.SHA256 == running {
			out = append(out, prev)
			continue
		}
		s.log(context.Background()).Warn("暂缓的节点在跑的配置本进程重现不出，这台服务器这一轮整台不发配置，等数据备好",
			zap.String("node_id", d.NodeID.String()))
		return nil, false
	}
	return out, true
}

// lastDocsOfflineTTL 是服务器全部机器断线后，它的整份文档还留多久（留着是为了重连后暂缓的节点有文档可沿用）。
// 过期的在下一台服务器断线时清掉，之后这台重连时暂缓的节点走「重现不出」（整台这一轮不发），不影响在线会话。
const lastDocsOfflineTTL = 30 * time.Minute

// serverDocs 是一台服务器最近一次排进下发的整份文档；offlineAt 非零是这台服务器全部机器断线的时刻。
type serverDocs struct {
	byNode    map[uuid.UUID]NodeConfigDoc
	offlineAt time.Time
}

// rememberDocs 记下这台服务器节点（将）有的整份文档（整份替换：拿掉的节点随之忘掉）。
func (m *Sessions) rememberDocs(serverID uuid.UUID, docs []NodeConfigDoc) {
	byNode := make(map[uuid.UUID]NodeConfigDoc, len(docs))
	for _, d := range docs {
		byNode[d.NodeID] = d
	}
	m.docsMu.Lock()
	defer m.docsMu.Unlock()
	if m.lastDocs == nil {
		m.lastDocs = map[uuid.UUID]serverDocs{}
	}
	m.lastDocs[serverID] = serverDocs{byNode: byNode}
}

// lastDocsOf 返回这台服务器最近一次排进下发的整份文档（只读，调用方不改）。
func (m *Sessions) lastDocsOf(serverID uuid.UUID) map[uuid.UUID]NodeConfigDoc {
	m.docsMu.Lock()
	defer m.docsMu.Unlock()
	return m.lastDocs[serverID].byNode
}

// forgetDocs 丢掉这台服务器的文档（删除、退役、整台吊销：Tombstone）。
func (m *Sessions) forgetDocs(serverID uuid.UUID) {
	m.docsMu.Lock()
	defer m.docsMu.Unlock()
	delete(m.lastDocs, serverID)
}

// docsOffline 记下这台服务器全部机器断线，并清掉断线超过 lastDocsOfflineTTL 的，lastDocs 不随服务器数只增不减。
func (m *Sessions) docsOffline(serverID uuid.UUID) {
	now := m.now()
	m.docsMu.Lock()
	defer m.docsMu.Unlock()
	if e, ok := m.lastDocs[serverID]; ok {
		e.offlineAt = now
		m.lastDocs[serverID] = e
	}
	for id, e := range m.lastDocs {
		if !e.offlineAt.IsZero() && now.Sub(e.offlineAt) > lastDocsOfflineTTL {
			delete(m.lastDocs, id)
		}
	}
}

// realignRostersLocked 让名单状态跟着配置里的节点集合走。
// 节点从配置里拿掉时（能力门跳过、文档生成失败等），节点端停掉入站、连同内核用户表和本地镜像一起丢掉；之后再加回来，
// 节点端是带空名单新建的，不会自己发 resync，名单又没变时 applyRosters 也不会再发，全体用户认证失败。
// 所以拿掉和加回时都置 needFull（作废确认版本、撤掉没发出的名单），加回时名单已算好就排一份全量；还没算好（只有 Hello
// 报的版本）就清掉 latestVersion，让下一次名单计算按新版本发全量。needFull 期间迟到的 ok 回执不写 confirmed，
// 否则全量会被当成「节点已有」撤掉、或降成增量。全量先撤后排，保证排在这次配置后面（节点端对先到的全量另有占位节点兜着）。
func (s *Session) realignRostersLocked(previous, want map[uuid.UUID]string) {
	for id := range previous {
		if _, ok := want[id]; ok {
			continue
		}
		if st := s.nodes[id]; st != nil {
			st.awaitFull()
			s.dropRosterLocked(id)
		}
	}
	for id := range want {
		if _, ok := previous[id]; ok {
			continue
		}
		st := s.nodes[id]
		if st == nil {
			continue
		}
		st.awaitFull()
		s.dropRosterLocked(id)
		if st.latest != nil {
			s.putRosterLocked(id, Outbound{Kind: OutUsersFull, Roster: st.latest})
		} else {
			st.latestVersion = ""
		}
	}
}

// awaitFull 记下节点端已没有名单：作废确认版本，等一份全量；等待起点也清掉，补发的全量出队时重新记（同版本也记）。
func (st *rosterState) awaitFull() {
	st.needFull = true
	st.confirmed = ""
	st.forceWanted = false
	st.sentAt = time.Time{}
}

// applyRosters 收一次名单计算的结果（这台服务器每个该跑的节点一份）：逐节点比对，只发变了的。
// 不在结果里的节点（已停）撤掉没发出的名单，状态置为不确定（回来时发全量）；已发名单留着做成员判定。
func (s *Session) applyRosters(seq uint64, rosters []NodeRoster) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq <= s.usersSeq || !s.acceptingLocked() {
		return
	}
	s.usersSeq = seq
	seen := make(map[uuid.UUID]bool, len(rosters))
	for i := range rosters {
		r := &rosters[i]
		seen[r.NodeID] = true
		st := s.nodes[r.NodeID]
		if st == nil {
			st = &rosterState{}
			s.nodes[r.NodeID] = st
		}
		s.offerRosterLocked(st, r)
	}
	for id, st := range s.nodes {
		if !seen[id] {
			st.latestVersion, st.latest, st.confirmed = "", nil, ""
			st.forceWanted = false
			s.dropRosterLocked(id)
		}
	}
}

// offerRosterLocked 处理一个节点的新名单 r。
func (s *Session) offerRosterLocked(st *rosterState, r *NodeRoster) {
	if st.latestVersion == r.Version {
		if st.latest == nil {
			// Hello 报告的版本与算出的一致：节点已有这份名单
			st.latest = r
			if st.sent == nil && st.confirmed == r.Version {
				st.sent = r
			}
		}
		return
	}
	st.latestVersion, st.latest = r.Version, r
	if st.sent != nil && st.sent.Version == r.Version && st.confirmed == r.Version {
		// 回到了节点已确认的版本：撤掉没发出的，什么也不用发
		s.dropRosterLocked(r.NodeID)
		return
	}
	msg := s.rosterMessageLocked(st, r)
	if msg.Kind == OutUsersFull {
		st.forceWanted = false
	}
	s.putRosterLocked(r.NodeID, msg)
}

// rosterMessageLocked 选增量还是全量：双方支持增量、节点确认在用的正是上次发出的版本，
// 且变更条数不超过 UsersDeltaMax、又小于全量人数，才发增量（增量不分块，全量按块发）。
func (s *Session) rosterMessageLocked(st *rosterState, r *NodeRoster) Outbound {
	if s.delta && st.sent != nil && st.confirmed != "" && st.confirmed == st.sent.Version && st.sent.Version != r.Version {
		upserted, removed := diffRoster(st.sent.Users, r.Users)
		n := len(upserted) + len(removed)
		if n <= UsersDeltaMax && n < len(r.Users) {
			return Outbound{Kind: OutUsersDelta, Roster: r, DeltaFrom: st.sent.Version, Upserted: upserted, Removed: removed}
		}
	}
	return Outbound{Kind: OutUsersFull, Roster: r}
}

// diffRoster 比较两份按 UID 升序的名单：新增或属性有变的（按 to 的值），以及移除的 UID（升序）。
func diffRoster(from, to []RosterUser) (upserted []RosterUser, removed []int64) {
	i, j := 0, 0
	for i < len(from) || j < len(to) {
		switch {
		case j >= len(to) || (i < len(from) && from[i].UID < to[j].UID):
			removed = append(removed, from[i].UID)
			i++
		case i >= len(from) || to[j].UID < from[i].UID:
			upserted = append(upserted, to[j])
			j++
		default:
			if from[i] != to[j] {
				upserted = append(upserted, to[j])
			}
			i++
			j++
		}
	}
	return upserted, removed
}

// HandleUsersAck 处理名单回执：ok 记确认版本并复位强制全量退避；失败则清空确认、标记待强制全量并走 forceFullLocked（指数退避）。
func (s *Session) HandleUsersAck(a UsersAck) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.nodes[a.NodeID]
	if st == nil {
		return
	}
	if a.OK {
		if st.needFull {
			// 节点端丢掉名单之前的回执：节点手里已没有这一版
			return
		}
		if st.sent != nil && st.sent.Version == a.Version && st.confirmed != a.Version && !st.sentAt.IsZero() {
			s.lastUsersAckAt = s.m.now()
			s.lastUsersAck = s.lastUsersAckAt.Sub(st.sentAt)
			if s.lastUsersAck < 0 {
				s.lastUsersAck = 0
			}
		}
		st.confirmed = a.Version
		st.forceGap = 0
		st.forceWanted = false
		return
	}
	st.confirmed = ""
	st.forceWanted = true
	s.forceFullLocked(a.NodeID, st)
}

// forceFullLocked 在 UsersAck 失败后排最新名单全量：首次立即发，之后按 forceGap 退避（翻倍至 ForcedFullMax）。
// forceWanted 被新版本全量清掉时到点也不再发；排上强制全量会清 forceWanted，避免与新版本全量重复。
func (s *Session) forceFullLocked(nodeID uuid.UUID, st *rosterState) {
	if !st.forceWanted || st.latest == nil || st.forcePending || !s.acceptingLocked() {
		return
	}
	now := s.m.now()
	if st.forceGap > 0 {
		if wait := st.forceGap - now.Sub(st.lastForced); wait > 0 {
			st.forcePending = true
			time.AfterFunc(wait, func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				st.forcePending = false
				// 等够了就发，不再按时钟复核间隔（时钟可注入，复核会让冻结的时钟永远等下去）
				if s.nodes[nodeID] == st && st.forceWanted && st.latest != nil && s.acceptingLocked() {
					s.sendForcedFullLocked(nodeID, st, s.m.now())
				}
			})
			return
		}
	}
	s.sendForcedFullLocked(nodeID, st, now)
}

// sendForcedFullLocked 排一次强制全量并推进退避间隔。
func (s *Session) sendForcedFullLocked(nodeID uuid.UUID, st *rosterState, now time.Time) {
	st.lastForced = now
	st.forceWanted = false
	if st.forceGap == 0 {
		st.forceGap = s.m.opt.ForcedFullGap
	} else {
		st.forceGap = min(2*st.forceGap, s.m.opt.ForcedFullMax)
	}
	s.putRosterLocked(nodeID, Outbound{Kind: OutUsersFull, Roster: st.latest})
}

// Has 实现 RosterMembership：节点 nodeID 上 uid 是否应计费。
// sent 非空时看当前与上一版真正发出过的名单，以及 removedGrace 内刚移出的 uid；sent 为空（会话刚建、名单尚未出队）时看 latest，
// 因节点会重发上一条流未确认的流量，这些用户仍属面板算出的正当名单。
func (s *Session) Has(nodeID uuid.UUID, uid int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.nodes[nodeID]
	if st == nil {
		return false
	}
	if st.sent == nil {
		return rosterHas(st.latest, uid)
	}
	if rosterHas(st.sent, uid) || rosterHas(st.prevSent, uid) {
		return true
	}
	at, ok := st.removed[uid]
	return ok && s.m.now().Sub(at) <= s.removedGrace()
}

var _ RosterMembership = (*Session)(nil)

// configAckExpected 报告这条回执的摘要是不是这个节点最近发出（或 Hello 时已一致）的那份。
func (s *Session) configAckExpected(nodeID uuid.UUID, sha string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	want, ok := s.cfgSent[nodeID]
	return ok && want == sha
}

// resendRuleSets 在节点回执 rule_set_missing 时调：把这个节点已发配置引用的规则集当成节点没有，排一条 RuleSets 补发。
// 节点收到后立即重装因缺规则集失败的配置（pdnd onRuleSets）；节点端同一条流上同一版配置的失败只报一次，不会来回重发。
func (s *Session) resendRuleSets(nodeID uuid.UUID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sets := s.cfgSentSets[nodeID]
	if !s.ruleSetsV1 || len(sets) == 0 {
		return
	}
	for _, rs := range sets {
		delete(s.ruleSetsSent, rs.SHA256)
	}
	s.pushLocked(&outItem{msg: Outbound{Kind: OutRuleSets, RuleSets: sets}, plain: true})
}
