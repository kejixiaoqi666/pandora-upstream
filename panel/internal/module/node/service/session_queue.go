package service

// 一条会话：有界发送队列（配置只留最新一份、每个节点的名单只留最新一份）、结束与收尾。

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
)

// outItem 是队列里的一条；配置与名单被新的取代时原地换掉内容（位置不变）。
type outItem struct {
	msg Outbound
	// cfg 是 OutConfig 出队时记为「已发」的节点 → 摘要
	cfg map[uuid.UUID]string
	// terminal 为真：发出后会话以 termErr 结束
	terminal bool
	// plain 为真：普通消息（Welcome、TrafficAck、Certificate），计入队列上限
	plain bool
}

// Session 是一台服务器下一台机器（实例）的一条在途控制流。传输层：Next 取要发的消息，Handle* 交收到的消息，结束时 Close。
type Session struct {
	m        *Sessions
	serverID uuid.UUID
	// instanceID 是这条流属于哪台机器；没分实例的老路径（测试、Open）等于服务器 id
	instanceID uuid.UUID
	id         string
	features   []string
	delta      bool
	// upgrade 是建流时由 Hello 定下的升级事实（session_upgrade.go），会话期间不变，读不加锁
	upgrade   fleetsvc.SessionUpgradeInfo
	preflight fleetsvc.UpgradePreflight // 由 mu 保护，只在这条会话里有效
	// transport 是这条流走的通道（Hello.Transport：TransportGRPC 等），会话期间不变，读不加锁
	transport string
	// configuredTransports 是建流时由 Hello 定下的节点已配置通道；会话期间不变，读不加锁。
	configuredTransports []string
	// dnsProviders、dnsKnown 是建流时由 Hello 定下的节点端 DNS 托管商清单（session_dns.go），会话期间不变，读不加锁
	dnsProviders map[string]bool
	dnsKnown     bool
	// defenseV1 是建流时协商出的 defense_v1（会话期间不变）；defenseSent 是已发给节点的开关修订号（持 mu 读写）。
	defenseV1 bool
	// accessV1 是建流时协商出的 access_v1（会话期间不变；面板没装配入账端口就不会协商）；
	// accessOffered 是节点在 Hello 里声明了 access_v1（开关切换后据此判断这条流要不要重连重新协商）。
	accessV1, accessOffered bool
	// auditV1 是建流时协商出的 audit_v1（会话期间不变；面板没装配审计端口就不会协商）
	auditV1 bool
	// accessGen 是建流读开关前记下的 Sessions.accessGen（会话期间不变）。
	accessGen   uint64
	defenseSent int64
	// rulesSent 是已发给节点的规则包序号（持 mu 读写）。
	rulesSent int64
	// ruleSetsV1 是建流时协商出的 rule_sets_v1（会话期间不变）；ruleSetsSent 是节点已有或已发出的分流规则集摘要（持 mu 读写），
	// 只在节点回执 rule_set_missing 时删掉对应的几份（重发）。
	ruleSetsV1   bool
	ruleSetsSent map[string]bool

	mu sync.Mutex
	// dnsWarned 记着已就哪份配置警告过「节点端不含所选托管商」（节点 id → 摘要）
	dnsWarned map[uuid.UUID]string
	// 发送队列；plain 是其中普通消息的条数（配置与名单按节点合并，条数以节点数为界，不计入上限）
	items   []*outItem
	plain   int
	cfgItem *outItem
	rosters map[uuid.UUID]*outItem
	wake    chan struct{}
	// termErr 非 nil：已排上终止消息，不再收新消息
	termErr error
	// err 非 nil：会话已结束；done 随之关闭
	err  error
	done chan struct{}

	// 下发状态（session_roster.go）
	cfgSeq, usersSeq              uint64
	lastUsersAck                  time.Duration
	lastUsersAckAt, lastTrafficAt time.Time
	// cfgWant 是节点在收完已排队配置后会有的配置（节点 id → 摘要）；cfgSent 是已发出（或 Hello 时已一致）的
	cfgWant, cfgSent map[uuid.UUID]string
	// cfgSentSets 是已发出的配置里各节点文档引用的规则集（rule_set_missing 时按它重发）
	cfgSentSets map[uuid.UUID][]RuleSetData
	nodes       map[uuid.UUID]*rosterState
	// groups 是最近一拍心跳报的出站组成员健康（session_groups.go）
	groups []NodeGroupMember
}

func newSession(ctx context.Context, m *Sessions, serverID uuid.UUID, id string, h Hello) *Session {
	s := &Session{
		m: m, serverID: serverID, instanceID: serverID, id: id,
		rosters: map[uuid.UUID]*outItem{},
		wake:    make(chan struct{}, 1),
		done:    make(chan struct{}),
		cfgWant: map[uuid.UUID]string{},
		cfgSent: map[uuid.UUID]string{},
		nodes:   map[uuid.UUID]*rosterState{},
	}
	for _, f := range panelFeatures {
		if slices.Contains(h.Features, f) {
			s.features = append(s.features, f)
		}
	}
	s.delta = slices.Contains(s.features, FeatureUsersDelta)
	s.defenseV1 = slices.Contains(s.features, FeatureDefenseV1)
	s.ruleSetsV1 = slices.Contains(s.features, FeatureRuleSets)
	s.ruleSetsSent = map[string]bool{}
	if s.ruleSetsV1 {
		for _, sha := range h.RuleSetSHA256 {
			s.ruleSetsSent[sha] = true
		}
	}
	s.accessOffered = slices.Contains(h.Features, FeatureAccessV1)
	m.mu.Lock()
	s.accessGen = m.accessGen
	m.mu.Unlock()
	if ab, ok := m.b.(AccessBackend); ok && s.accessOffered && ab.AccessEnabled(ctx) {
		s.features = append(s.features, FeatureAccessV1)
		s.accessV1 = true
	}
	if ab, ok := m.b.(AuditBackend); ok && slices.Contains(h.Features, FeatureAudit) && ab.AuditEnabled() {
		s.features = append(s.features, FeatureAudit)
		s.auditV1 = true
	}
	s.dnsProviders, s.dnsKnown = parseDNSProviders(h.Features)
	// InstanceID 在 UpgradeSessions 里按 s.instanceID 填（登记时才定下）
	ai := agentInfo(h)
	s.upgrade = fleetsvc.SessionUpgradeInfo{
		PreflightV1:  slices.Contains(s.features, FeatureUpgradePreflight),
		UpgradeV1:    slices.Contains(s.features, FeatureUpgradeV1),
		RevertV1:     slices.Contains(s.features, FeatureRevertV1),
		BuildSerial:  h.BuildSerial,
		Arch:         strings.ToLower(strings.TrimSpace(h.Host.Arch)),
		AgentVersion: ai.AgentVersion,
		BinarySHA256: ai.BinarySHA256,
	}
	s.transport = h.Transport
	s.configuredTransports = slices.Clone(h.ConfiguredTransports)
	for id, sha := range h.AppliedConfigs {
		s.cfgWant[id] = sha
		s.cfgSent[id] = sha
	}
	for id, v := range h.AppliedUsers {
		s.nodes[id] = &rosterState{latestVersion: v, confirmed: v}
	}
	return s
}

// ID 是会话 id（Welcome.session_id，日志用）。
func (s *Session) ID() string { return s.id }

// ServerID 是这条流的服务器 id。
func (s *Session) ServerID() uuid.UUID { return s.serverID }

// Done 在会话结束时关闭。
func (s *Session) Done() <-chan struct{} { return s.done }

// Err 是会话结束的原因；没结束时为 nil。
func (s *Session) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *Session) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// accepting 报告还收不收新消息（调用方持有 s.mu）。
func (s *Session) acceptingLocked() bool { return s.err == nil && s.termErr == nil }

// pushLocked 追加一条；普通消息超过上限就断流，让节点重连后重新对齐（调用方持有 s.mu）。返回 false 表示没收下。
func (s *Session) pushLocked(it *outItem) bool {
	if !s.acceptingLocked() {
		return false
	}
	if it.plain {
		if s.plain >= s.m.opt.QueueLimit {
			s.closeLocked(ErrSessionOverflow)
			return false
		}
		s.plain++
	}
	s.items = append(s.items, it)
	s.signal()
	return true
}

// enqueue 排一条普通消息（Welcome、TrafficAck、Certificate、Command.upgrade）。
// 返回 false 表示没收下（会话在结束中或队列满已断流）。
func (s *Session) enqueue(msg Outbound) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pushLocked(&outItem{msg: msg, plain: true})
}

// putConfigLocked 排一份全量配置；队列里还有没发出的配置就原地换掉。
// 配置引用到、节点还没有的规则集挂在同一条上，传输层先发规则集再发配置（替换时按新配置重算）。
func (s *Session) putConfigLocked(msg Outbound, cfg map[uuid.UUID]string) {
	if !s.acceptingLocked() {
		return
	}
	msg.Config.RuleSets = nil
	if s.ruleSetsV1 {
		for _, d := range msg.Config.Nodes {
			for _, rs := range d.RuleSets {
				if !s.ruleSetsSent[rs.SHA256] && !slices.ContainsFunc(msg.Config.RuleSets, func(x RuleSetData) bool { return x.SHA256 == rs.SHA256 }) {
					msg.Config.RuleSets = append(msg.Config.RuleSets, rs)
				}
			}
		}
		slices.SortFunc(msg.Config.RuleSets, func(a, b RuleSetData) int { return strings.Compare(a.SHA256, b.SHA256) })
	}
	if s.cfgItem != nil {
		s.cfgItem.msg, s.cfgItem.cfg = msg, cfg
		s.signal()
		return
	}
	it := &outItem{msg: msg, cfg: cfg}
	if s.pushLocked(it) {
		s.cfgItem = it
	}
}

// putRosterLocked 排一个节点的名单（全量或增量）；队列里这个节点还有没发出的名单就原地换掉。
func (s *Session) putRosterLocked(nodeID uuid.UUID, msg Outbound) {
	if !s.acceptingLocked() {
		return
	}
	if it := s.rosters[nodeID]; it != nil {
		it.msg = msg
		s.signal()
		return
	}
	it := &outItem{msg: msg}
	if s.pushLocked(it) {
		s.rosters[nodeID] = it
	}
}

// dropRosterLocked 撤掉队列里这个节点还没发出的名单。
func (s *Session) dropRosterLocked(nodeID uuid.UUID) {
	it := s.rosters[nodeID]
	if it == nil {
		return
	}
	delete(s.rosters, nodeID)
	if i := slices.Index(s.items, it); i >= 0 {
		s.items = slices.Delete(s.items, i, i+1)
	}
}

// terminate 清空队列、只排一条终止消息（Tombstone 或 reconnect），发出后以 err 结束；还没发出的 Welcome 留在队首
// （流上第一条一定是 Welcome，终止消息紧随其后）。TerminateGrace 内没发出去（节点不读）就强关。已在结束中的会话不再处理。
func (s *Session) terminate(msg Outbound, err error) {
	s.mu.Lock()
	if !s.acceptingLocked() {
		s.mu.Unlock()
		return
	}
	var keep []*outItem
	if len(s.items) > 0 && s.items[0].msg.Kind == OutWelcome {
		keep = append(keep, s.items[0])
	}
	s.items = append(keep, &outItem{msg: msg, terminal: true})
	s.plain = len(keep)
	s.cfgItem = nil
	clear(s.rosters)
	s.termErr = err
	s.signal()
	s.mu.Unlock()
	time.AfterFunc(s.m.opt.TerminateGrace, func() { s.closeWith(err) })
}

// Tombstone 给这一条会话发 Command.tombstone 再结束它（以 ErrSessionTombstoned 结束）。只作用于这条会话，
// 不按服务器找：登记后复核身份失败、续期发现身份已失效时用，免得误伤已经取代它的新流。
func (s *Session) Tombstone(reason string) {
	s.terminate(Outbound{Kind: OutTombstone, Reason: reason}, ErrSessionTombstoned)
}

// Ending 报告会话是否已排上终止消息或已结束；接收循环据此丢掉之后收到的消息（不再入账流量与在线）。
func (s *Session) Ending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.acceptingLocked()
}

// closeWith 结束会话（只认第一次的原因），唤醒阻塞在 Next 上的发送循环。不动登记表。
func (s *Session) closeWith(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeLocked(err)
}

func (s *Session) closeLocked(err error) {
	if s.err != nil {
		return
	}
	s.err = err
	s.items = nil
	s.plain = 0
	s.cfgItem = nil
	clear(s.rosters)
	close(s.done)
}

// Close 由传输层在流结束时调（defer）：结束会话并移出登记（只移除自己）。
func (s *Session) Close(err error) {
	if err == nil {
		err = ErrSessionPeerGone
	}
	s.closeWith(err)
	s.m.unregister(s)
}

// Next 阻塞到有消息可发：返回下一条；会话已结束时返回结束原因；ctx 结束返回 ctx.Err()。
// 只能由一个发送循环调用。出队即记为「已发出」（名单成员判定、配置回执核对按它）。
func (s *Session) Next(ctx context.Context) (Outbound, error) {
	for {
		s.mu.Lock()
		if s.err != nil {
			err := s.err
			s.mu.Unlock()
			return Outbound{}, err
		}
		if len(s.items) > 0 {
			it := s.items[0]
			s.items[0] = nil
			s.items = s.items[1:]
			s.onDequeueLocked(it)
			s.mu.Unlock()
			return it.msg, nil
		}
		s.mu.Unlock()
		select {
		case <-s.wake:
		case <-s.done:
		case <-ctx.Done():
			return Outbound{}, ctx.Err()
		}
	}
}

// onDequeueLocked 记下出队的消息；终止消息出队后会话以 termErr 结束（这条照样返回给发送循环发出去）。
func (s *Session) onDequeueLocked(it *outItem) {
	switch {
	case it.terminal:
		s.closeLocked(s.termErr)
	case it.plain:
		s.plain--
		// 补发的规则集（resendRuleSets）出队即记为节点已有
		for _, rs := range it.msg.RuleSets {
			s.ruleSetsSent[rs.SHA256] = true
		}
	case it.msg.Kind == OutConfig:
		if s.cfgItem == it {
			s.cfgItem = nil
		}
		s.cfgSent = it.cfg
		s.cfgSentSets = map[uuid.UUID][]RuleSetData{}
		for _, d := range it.msg.Config.Nodes {
			if len(d.RuleSets) > 0 {
				s.cfgSentSets[d.NodeID] = d.RuleSets
			}
		}
		for _, rs := range it.msg.Config.RuleSets {
			s.ruleSetsSent[rs.SHA256] = true
		}
	case it.msg.Roster != nil:
		id := it.msg.Roster.NodeID
		if s.rosters[id] == it {
			delete(s.rosters, id)
		}
		if st := s.nodes[id]; st != nil {
			st.shiftSent(it.msg.Roster, s.m.now(), s.removedGrace())
			// needFull 期间排的只会是全量（confirmed 为空）。节点已在发出的配置里时出队的全量才补得上丢掉的名单；
			// 不在时它只落进节点端的占位节点，下一份不含它的配置会删掉
			if _, inCfg := s.cfgSent[id]; st.needFull && inCfg {
				st.needFull = false
			}
		}
	}
}
