package service

// 会话管理：按服务器维护一条在途控制流，负责对齐、名单与配置下发、回执、心跳、续期、吊销断流、
// 重启前错峰重连。传输层（grpc/control.go）只做收发与 proto 互转，业务都在这里。
//
// 并发模型：
//   - Sessions.mu 只护登记表（服务器 id → 在途会话）；Session.mu 护这条会话的发送队列与下发状态。
//     持有 Sessions.mu 时不调 Session 的方法，反之亦然，所以没有锁序问题。
//   - 每次读名单或读配置之前各取一个新的递增序号（配置与名单分开取）；会话只接受比上次更大的序号的结果，
//     先取号的读晚到时直接丢掉。保证的是：取号之前已提交的变更，这次读一定看得到；取号之后才提交的变更，
//     提交后会推进纪元、触发新一轮，新一轮的序号更大，最终以它为准。序号大不代表读到的数据一定更新（两次读可能交错），
//     由「每次提交后必有一轮序号更大的重算」兜底。
//   - 建流对齐合批（session_align.go）：同一时段到达的建流共用一次配置与名单读，一批取一对序号（先配置后名单）；
//     批是串行的，同时只有一批在读库。
//   - 日志：server_id 只由 gRPC 鉴权拦截器挂在流 ctx 的 logger 上（grpc/interceptors.go），会话层只加 session_id。

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	fleetsvc "github.com/aegispanel/aegis/internal/module/fleet/service"
	plog "github.com/aegispanel/aegis/internal/pkg/log"
)

// FeatureUsersDelta 是「能收名单增量」的能力名（Hello.features / Welcome.features）。
const FeatureUsersDelta = "users_delta"

// FeatureUpgradeV1 是「能收 Command.upgrade」的能力名（Hello.features / Welcome.features）。
// pdnd 只在 buildSerial > 0 且 root 侧助手已安装时声明。升级任务本身在 fleet 模块。
const FeatureUpgradeV1 = "upgrade_v1"

// UsersChunkSize 是 UsersFull 每块的人数。一人编码后最多约 70 字节（含连接数上限），450 人一块不到 32 KB
// （加连接数上限之前是约 60 字节、500 人；各字段都取最长编码时 500 人一块最坏 34634 字节、落进 1 MB 档，450 人最坏 31184）：
// gRPC 的发送缓冲按档取（256 B、4 KB、16 KB、32 KB、1 MB），32 KB 到 1 MB 之间的消息一律占一块 1 MB 的缓冲，
// 面板重启后几百条流同时发全量时，块大就是几百 MB 的瞬时内存（同机闸门 10-14 量到）。
// 守卫是 grpc 包的 TestUsersFullChunkFitsSendBuffer。
const UsersChunkSize = 450

// UsersDeltaMax 是一份增量最多的变更条数（新增或改了的加移除的）；超过就发全量。增量不分块。
const UsersDeltaMax = 5000

// panelFeatures 是面板支持的可选能力。
var panelFeatures = []string{FeatureUsersDelta, FeatureUpgradeV1, FeatureDefenseV1, FeatureHy2Hop,
	FeatureProtoHY3, FeatureProtoFless, FeatureProtoFraw, FeatureFrawMedia, FeatureSSUoT, FeatureBandwidthLimit, FeatureRuleSets,
	FeatureOutboundGroup, FeatureSendThrough, FeatureListenIP, FeatureConnLimit, FeatureSniff, FeatureRealitySIDMark}

// 会话结束的原因（传输层译成 gRPC 状态码）。
var (
	// ErrSessionSuperseded：同一服务器的新流到了，旧流关闭（codes.Aborted）。
	ErrSessionSuperseded = errors.New("node: 会话被同一服务器的新流取代")
	// ErrSessionTombstoned：身份已吊销或服务器已删除，已发 Tombstone（codes.PermissionDenied）。
	ErrSessionTombstoned = errors.New("node: 接入身份已吊销或服务器已删除")
	// ErrSessionOverflow：发送队列满了，断流让节点重连后重新对齐（codes.ResourceExhausted）。
	ErrSessionOverflow = errors.New("node: 会话发送队列已满")
	// ErrSessionRenegotiate：面板要这条流重连、重新协商可选能力（访问留证开关切换后），已发 reconnect（codes.Unavailable）。
	ErrSessionRenegotiate = errors.New("node: 面板要求重连以重新协商")
	// ErrSessionShutdown：面板正在停止，已发 reconnect（codes.Unavailable）。
	ErrSessionShutdown = errors.New("node: 面板正在停止")
	// ErrSessionPeerGone：节点断开或流的 ctx 结束。
	ErrSessionPeerGone = errors.New("node: 节点已断开")
)

// SessionBackend 是会话管理要用的数据面：名单与配置、上报入账、
// 续期、会话自己的落库（session_store.go）。*Service 实现它；测试换成假的。
type SessionBackend interface {
	Rosters(ctx context.Context, serverIDs []uuid.UUID) (map[uuid.UUID][]NodeRoster, error)
	ServerConfigs(ctx context.Context, serverIDs []uuid.UUID) (map[uuid.UUID][]NodeConfigDoc, error)
	IngestTraffic(ctx context.Context, serverID uuid.UUID, r TrafficReport, m RosterMembership) error
	IngestOnline(ctx context.Context, serverID uuid.UUID, entries []OnlineEntry, m RosterMembership) error
	RenewCertificate(ctx context.Context, serverID uuid.UUID, certSerial *big.Int, csrDER []byte) (chainPEM, caPEM []byte, err error)
	RecordHello(ctx context.Context, serverID uuid.UUID, h Hello, at time.Time) error
	// RecordHeartbeat 记一拍心跳；m 是这一拍带的机器指标，没带为 nil
	RecordHeartbeat(ctx context.Context, serverID uuid.UUID, nodes []NodeRuntime, m *HostMetrics, at time.Time) error
	RecordConfigAck(ctx context.Context, serverID uuid.UUID, ack ConfigAck, at time.Time) error
	// RecordUpgradeReport 按节点回报对账升级任务（upgrades.go）
	RecordUpgradeReport(ctx context.Context, serverID uuid.UUID, r fleetsvc.UpgradeReport, at time.Time) error
}

// SessionOptions 是会话管理的参数；零值项取缺省（见 withDefaults）。
type SessionOptions struct {
	// QueueLimit 是每条流发送队列里普通消息（Welcome、TrafficAck、Certificate）的条数上限，缺省 256；
	// 配置只留一份、名单每节点只留一份，以节点数为界，不计入
	QueueLimit int
	// PushInterval、HeartbeatInterval 写进 Welcome，缺省 60 秒、30 秒
	PushInterval, HeartbeatInterval time.Duration
	// EpochPoll 是读纪元值的间隔，缺省 5 秒；FullResync 是 Redis 读不到时的全量比对间隔，缺省 15 秒
	EpochPoll, FullResync time.Duration
	// MinRoundGap 是两轮重算之间的最小间隔，缺省 1 秒；RetryDelay 是一轮失败后的重试间隔，缺省 5 秒
	MinRoundGap, RetryDelay time.Duration
	// ForcedFullGap 是同一节点因 UsersAck 失败而重发全量的起始间隔，缺省 5 秒；连续失败每次翻倍，封顶 ForcedFullMax，成功回执复位
	ForcedFullGap time.Duration
	// ForcedFullMax 是 UsersAck 失败后强制重发全量的退避上限，缺省 5 分钟
	ForcedFullMax time.Duration
	// TerminateGrace 是发了 Tombstone / reconnect 之后等它发出去的最长时间，过了就强关，缺省 5 秒
	TerminateGrace time.Duration
	// ShutdownBase、ShutdownSpread：停机时第 i 个会话的 reconnect in_ms = Base + i×Spread/n，缺省 2 秒、10 秒
	ShutdownBase, ShutdownSpread time.Duration
	// AlignTimeout 是建流对齐（记 Hello、等这批读完）的总时限，也是一批读库的时限；缺省 10 秒，短于节点端等 Welcome 的 15 秒。
	// 超时回 Unavailable，节点退避重连
	AlignTimeout time.Duration
}

func (o SessionOptions) withDefaults() SessionOptions {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	if o.QueueLimit <= 0 {
		o.QueueLimit = 256
	}
	def(&o.PushInterval, 60*time.Second)
	def(&o.HeartbeatInterval, 30*time.Second)
	def(&o.EpochPoll, 5*time.Second)
	def(&o.FullResync, 15*time.Second)
	def(&o.MinRoundGap, time.Second)
	def(&o.RetryDelay, 5*time.Second)
	def(&o.ForcedFullGap, 5*time.Second)
	def(&o.ForcedFullMax, 5*time.Minute)
	def(&o.TerminateGrace, 5*time.Second)
	def(&o.ShutdownBase, 2*time.Second)
	def(&o.ShutdownSpread, 10*time.Second)
	def(&o.AlignTimeout, 10*time.Second)
	return o
}

// Sessions 是会话管理器：按服务器登记在途流，纪元变化时重算名单与配置并下发。实现 SessionControl。
type Sessions struct {
	b   SessionBackend
	rdb *redis.Client
	opt SessionOptions
	now func() time.Time

	// seq 是名单与配置计算的序号（见文件头）
	seq atomic.Uint64

	mu sync.Mutex
	// byServer 是服务器 id → 实例 id → 在途会话：同一服务器可以有多台机器（实例）同时连着，同一台机器的新流才取代它的旧流
	byServer map[uuid.UUID]map[uuid.UUID]*Session
	closing  bool
	// accessGen 是访问留证的协商代数，RenegotiateAccess 每调一次加一；accessWant 是那次调用给的开关新值。
	// 建流读开关前记下代数，登记时代数变了就说明读到的可能是旧值（RenegotiateAccess 扫描时这条流还没登记）。
	accessGen  uint64
	accessWant bool

	// align 是建流对齐合批的排队状态（session_align.go）
	align alignQueue

	// docsMu 只护 lastDocs（叶子锁，持 Session.mu 时也可以拿）。lastDocs 是服务器 id → 节点 id → 节点（将）有的整份文档（最近一次配置计算排进下发或核对一致的），
	// 换流不丢：暂缓的节点在节点端摘要对得上时照它保留上一份完整文档，别的节点照新的全量增删改（session_roster.go 的 heldDocsLocked）。
	// Tombstone（删除、退役、整台吊销）时清掉；全部机器断线超过 lastDocsOfflineTTL 的在下一次有服务器断线时清掉。
	docsMu   sync.Mutex
	lastDocs map[uuid.UUID]serverDocs

	// 纪元轮次的待办（session_epoch.go）
	dirtyMu                 sync.Mutex
	dirtyUsers, dirtyConfig bool
	wake                    chan struct{}
}

// NewSessionManager 构造会话管理器。rdb 为 nil 时不订阅通知，按 FullResync 周期全量比对。
func NewSessionManager(b SessionBackend, rdb *redis.Client, opt SessionOptions) *Sessions {
	opt = opt.withDefaults()
	return &Sessions{
		b: b, rdb: rdb, opt: opt, now: time.Now,
		byServer: map[uuid.UUID]map[uuid.UUID]*Session{},
		wake:     make(chan struct{}, 1),
	}
}

// NewSessions 用本 service 作数据面构造会话管理器。装配：m := svc.NewSessions(opt)；svc.UseSessions(m)；
// serve 里 go m.Run(ctx)，停机时在 gRPC 服务 GracefulStop 之前调 m.Shutdown(ctx)。
func (s *Service) NewSessions(opt SessionOptions) *Sessions {
	return NewSessionManager(s, s.rdb, opt)
}

// SessionManager 返回装配进来的会话管理器（UseSessions 传入的 *Sessions）；没装配返回 nil。
func (s *Service) SessionManager() *Sessions {
	m, _ := s.sessions.(*Sessions)
	return m
}

var _ SessionControl = (*Sessions)(nil)

// Len 是在途会话数（一台服务器的多台机器各算一条）。
func (m *Sessions) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, inst := range m.byServer {
		n += len(inst)
	}
	return n
}

// Online 报告这台服务器是否有在途会话（任一台机器连着就算在线）。
func (m *Sessions) Online(serverID uuid.UUID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.byServer[serverID]) > 0
}

// sessionsOf 是这台服务器全部在途会话（按实例 id 升序）；没有返回空。
func (m *Sessions) sessionsOf(serverID uuid.UUID) []*Session {
	m.mu.Lock()
	inst := m.byServer[serverID]
	out := make([]*Session, 0, len(inst))
	for _, s := range inst {
		out = append(out, s)
	}
	m.mu.Unlock()
	slices.SortFunc(out, func(a, b *Session) int { return sessionCmpID(a.instanceID, b.instanceID) })
	return out
}

// primary 是这台服务器「代表」的那条会话：主实例（实例 id 等于服务器 id）优先，否则实例 id 最小的。
// 只给「一台服务器只能有一个答案」的地方用（在线升级的事实与命令）；没有在途会话返回 nil。
func (m *Sessions) primary(serverID uuid.UUID) *Session {
	ss := m.sessionsOf(serverID)
	for _, s := range ss {
		if s.instanceID == serverID {
			return s
		}
	}
	if len(ss) > 0 {
		return ss[0]
	}
	return nil
}

// onlineIDs 是全部有在途会话的服务器 id（升序，便于测试与日志）。
func (m *Sessions) onlineIDs() []uuid.UUID {
	m.mu.Lock()
	ids := make([]uuid.UUID, 0, len(m.byServer))
	for id, inst := range m.byServer {
		if len(inst) > 0 {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	slices.SortFunc(ids, sessionCmpID)
	return ids
}

// Open 登记一条新流（收到 Hello 之后调）：Welcome 在登记前排进队列，所以一定是第一条；传输层在 Open 返回后才起发送与接收循环，
// 所以这次对齐（配置与名单的首读）在任何消息发出、任何上报被处理之前已经完成，每个节点的 latest 名单已就位，
// 新会话一开始收到的流量上报照样能按名单计费。同一服务器的旧流被取代；出错时会话已关闭并移出登记。
func (m *Sessions) Open(ctx context.Context, serverID uuid.UUID, h Hello) (*Session, error) {
	return m.OpenVerified(ctx, serverID, h, nil)
}

// ErrUpgradeOutcomeUnrecorded 是 Hello 带来的上一次升级结局没能记账（SessionBackend.RecordHello 返回）：建流失败、不发 Welcome，
// 节点留着本机结局文件，退避重连后再报。
var ErrUpgradeOutcomeUnrecorded = errors.New("node: 升级结局没记上")

// ErrAlignBusy 是建流对齐在 AlignTimeout 内没等到结果（前面的批还没读完，或这批没读完）：回 Unavailable，节点退避重连。
var ErrAlignBusy = errors.New("node: 建流对齐超时")

// OpenVerified 同 Open，另在两处调 verify 复核身份（传输层传 AuthorizeSession；nil 表示不复核）：
//   - 登记前：已失效的身份不取代合法的在途流，直接回 ErrSessionRevoked，不留任何副作用；
//   - 登记后、记 Hello 与对齐读之前：与吊销并发时，要么吊销方的 Tombstone 找得到已登记的流，要么这次复核看到吊销。
//     复核失败时会话已登记并已 Tombstone（发出后断流），返回的会话照常交给收发循环送出 Tombstone，不做对齐读、不记 Hello。
func (m *Sessions) OpenVerified(ctx context.Context, serverID uuid.UUID, h Hello, verify func(context.Context) error) (*Session, error) {
	return m.OpenInstanceVerified(ctx, serverID, serverID, h, verify)
}

// OpenInstanceVerified 同 OpenVerified，另指明这条流属于哪台机器（instanceID）：同一服务器的不同机器各占一条流，
// 只有同一台机器的新流才取代它自己的旧流。OpenVerified 等价于实例 id 取服务器 id（主实例）。
func (m *Sessions) OpenInstanceVerified(ctx context.Context, serverID, instanceID uuid.UUID, h Hello, verify func(context.Context) error) (*Session, error) {
	if verify != nil {
		if err := verify(ctx); err != nil {
			return nil, err
		}
	}
	sid, err := uuid.NewV7()
	if err != nil {
		sid = uuid.New()
	}
	s := newSession(ctx, m, serverID, sid.String(), h)
	s.instanceID = instanceID
	ctx = withInstance(ctx, instanceID)
	// server_id 已由 gRPC 鉴权拦截器挂在 ctx 的 logger 上
	log := plog.From(ctx).With(zap.String("session_id", s.id))

	at := m.now()
	s.enqueue(Outbound{Kind: OutWelcome, Welcome: Welcome{
		SessionID:         s.id,
		Features:          s.features,
		PushInterval:      m.opt.PushInterval,
		HeartbeatInterval: m.opt.HeartbeatInterval,
		ServerTime:        at,
		TransportOrder:    m.loadTransportOrder(ctx),
	}})

	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return nil, ErrSessionShutdown
	}
	inst := m.byServer[serverID]
	if inst == nil {
		inst = map[uuid.UUID]*Session{}
		m.byServer[serverID] = inst
	}
	hopBefore := sessionsGatedFeatures(inst)
	old := inst[instanceID]
	inst[instanceID] = s
	hopChanged := hopBefore != sessionsGatedFeatures(inst)
	renegotiate := s.accessOffered && m.accessGen != s.accessGen && s.accessV1 != m.accessWant
	m.mu.Unlock()
	if hopChanged {
		m.markDirty(false, true)
	}
	if old != nil {
		log.Info("同一台机器的新流到达，关闭旧流", zap.String("old_session_id", old.id), zap.String("instance_id", instanceID.String()))
		old.closeWith(ErrSessionSuperseded)
	}
	if verify != nil {
		if err := verify(ctx); err != nil {
			if errors.Is(err, ErrSessionRevoked) {
				log.Warn("登记后复核发现身份已失效，发 Tombstone")
				s.Tombstone(TombstoneIdentityRevoked)
				return s, nil
			}
			s.Close(ErrSessionPeerGone)
			return nil, err
		}
	}

	// 从这里起是建流对齐，记 Hello 与等这批读完共用一个期限 AlignTimeout
	actx, cancel := context.WithTimeout(ctx, m.opt.AlignTimeout)
	defer cancel()
	if err := m.b.RecordHello(actx, serverID, h, at); err != nil {
		if errors.Is(err, ErrUpgradeOutcomeUnrecorded) {
			log.Warn("升级结局没记上，断开让节点留着结局文件重连再报", zap.Error(err))
			s.Close(ErrSessionPeerGone)
			return nil, err
		}
		// 主机信息与心跳时间只是展示；对齐照常做
		log.Warn("记录 Hello 失败", zap.Error(err))
	}
	// 配置与名单的首读交给对齐器合批（session_align.go）
	r, err := m.awaitAlign(ctx, actx, serverID)
	if err != nil {
		s.Close(ErrSessionPeerGone)
		return nil, err
	}
	// 先配置后名单：新节点先有入站再收用户
	s.warnUnsupportedDNS(ctx, r.cfgs)
	s.applyConfig(r.cfgSeq, r.cfgs)
	s.applyRosters(r.usersSeq, r.rosters)
	s.pushDefenseFromBackend(ctx)
	s.pushRulesFromBackend(ctx)
	log.Info("节点会话已建立", zap.String("agent_version", h.AgentVersion), zap.Strings("features", s.features))
	if renegotiate {
		// 建流读开关之后、登记之前开关切换过，RenegotiateAccess 没扫到这条流：照常建完（Hello 已记），再让它重连重新协商
		log.Info("建流期间访问留证开关切换过，要求重连重新协商", zap.Bool("access_v1", s.accessV1))
		s.terminate(Outbound{Kind: OutReconnect, Reconnect: m.spreadReconnect(0, 1)}, ErrSessionRenegotiate)
	}
	return s, nil
}

// unregister 把 s 移出登记（只移除自己，不动取代者）。
func (m *Sessions) unregister(s *Session) {
	m.mu.Lock()
	hopChanged, offline := false, false
	if inst := m.byServer[s.serverID]; inst[s.instanceID] == s {
		hopBefore := sessionsGatedFeatures(inst)
		delete(inst, s.instanceID)
		hopChanged = hopBefore != sessionsGatedFeatures(inst)
		if len(inst) == 0 {
			delete(m.byServer, s.serverID)
			offline = true
		}
	}
	m.mu.Unlock()
	if offline {
		m.docsOffline(s.serverID)
	}
	if hopChanged {
		m.markDirty(false, true)
	}
}

// Tombstone 给这台服务器全部机器的在途流发 Command.tombstone 再关闭；没有在途流时什么也不做。
func (m *Sessions) Tombstone(serverID uuid.UUID, reason string) {
	// 删除、退役、整台吊销：没有在途流也丢掉文档缓存（不再重连）
	m.forgetDocs(serverID)
	for _, s := range m.sessionsOf(serverID) {
		s.terminate(Outbound{Kind: OutTombstone, Reason: reason}, ErrSessionTombstoned)
	}
}

// TombstoneInstance 只给这一台机器的在途流发 Command.tombstone 再关闭（吊销单台机器用）；这台机器没有在途流时什么也不做。
func (m *Sessions) TombstoneInstance(serverID, instanceID uuid.UUID, reason string) {
	for _, s := range m.sessionsOf(serverID) {
		if s.instanceID == instanceID {
			s.terminate(Outbound{Kind: OutTombstone, Reason: reason}, ErrSessionTombstoned)
		}
	}
}

// Shutdown 在面板停止前调：不再接新流，给每个会话发 reconnect（in_ms 在 ShutdownSpread 内错开，带一点抖动），
// 发出后关流；等全部会话结束或 ctx 到期（到期时强关剩下的）。
func (m *Sessions) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	m.closing = true
	all := make([]*Session, 0, len(m.byServer))
	for _, inst := range m.byServer {
		for _, s := range inst {
			all = append(all, s)
		}
	}
	m.mu.Unlock()
	slices.SortFunc(all, func(a, b *Session) int {
		if c := sessionCmpID(a.serverID, b.serverID); c != 0 {
			return c
		}
		return sessionCmpID(a.instanceID, b.instanceID)
	})

	for i, s := range all {
		s.terminate(Outbound{Kind: OutReconnect, Reconnect: m.spreadReconnect(i, len(all))}, ErrSessionShutdown)
	}

	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for m.Len() > 0 {
		select {
		case <-ctx.Done():
			for _, s := range all {
				s.closeWith(ErrSessionShutdown)
			}
			return ctx.Err()
		case <-tick.C:
		}
	}
	return nil
}

// spreadReconnect 是一批 n 个会话里第 i 个的 reconnect：in_ms = Base + i×Spread/n，带一点抖动，免得同时重连。
func (m *Sessions) spreadReconnect(i, n int) Reconnect {
	in := m.opt.ShutdownBase + time.Duration(int64(m.opt.ShutdownSpread)*int64(i)/int64(n))
	jitter := m.opt.ShutdownSpread / time.Duration(n)
	if jitter < 100*time.Millisecond {
		jitter = 100 * time.Millisecond
	}
	return Reconnect{In: in, Jitter: jitter}
}

// RenegotiateAccess 在访问留证开关切换提交后调：节点声明了 access_v1、而这条流协商的结果与新值对不上的会话，
// 发 Command.reconnect（与停机同样错开）后关流，节点重连时按新开关重新协商——打开后开始上传，关掉后停止上传。
// 只断控制流：节点端断流只复位协商状态，入站与内核照常服务，用户连接不受影响（pdnd node/server.go 的 EventDisconnected）。
// 没声明 access_v1 的、协商结果已经对得上的会话不动。正在建流、还没登记的流由 Open 登记时按协商代数补判（accessGen）。
func (m *Sessions) RenegotiateAccess(enabled bool) {
	m.mu.Lock()
	m.accessGen++
	m.accessWant = enabled
	var stale []*Session
	for _, inst := range m.byServer {
		for _, s := range inst {
			if s.accessOffered && s.accessV1 != enabled {
				stale = append(stale, s)
			}
		}
	}
	m.mu.Unlock()
	slices.SortFunc(stale, func(a, b *Session) int {
		if c := sessionCmpID(a.serverID, b.serverID); c != 0 {
			return c
		}
		return sessionCmpID(a.instanceID, b.instanceID)
	})
	for i, s := range stale {
		s.terminate(Outbound{Kind: OutReconnect, Reconnect: m.spreadReconnect(i, len(stale))}, ErrSessionRenegotiate)
	}
}

// sessionCmpID 按字节序比较两个 id（与 PostgreSQL uuid 的排序一致）。
func sessionCmpID(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) }

var _ SessionBackend = (*Service)(nil)
