package kernel

import (
	"context"
	"errors"
	"fmt"
	"github.com/aegispanel/nodeagent/kernel/base"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/access"
	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/internal/meter"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// NativeCore is the control/data-plane owner for Pandora's native protocol
// adapters. It implements the existing node Core contract so the panel client
// can migrate without knowing which protocol adapter is active.
type NativeCore struct {
	mu       sync.RWMutex
	ctx      context.Context
	started  bool
	closed   bool
	registry *AdapterRegistry
	inbounds map[string]*nativeInbound
	// desired records the newest AddInbound/DelInbound intent for each tag.
	// An adapter can take a while to bind its listener; checking this epoch
	// before publishing prevents an older start from resurrecting after a
	// newer replacement or deletion.
	desired  map[string]uint64
	seq      uint64
	applyMu  sync.Mutex
	applyTag map[string]*sync.Mutex
	// connErrors 是全部入站共用的连接失败日志出口，见 connerror_log.go。
	connErrors *connErrorLogSink
	// certs 给 acme 入站取证书，经 SetCertSource 装配；nil 时 acme 入站报 cert_pending。
	certs core.CertSource
	// realityDestDial 经 SetRealityDestDial 装配，nil 用缺省（只连公网、不连本机）。
	realityDestDial RealityDialContext
	// access 是访问留证记录器，经 SetAccessRecorder 装配；nil 表示关闭（缺省），数据面入口什么都不做。
	access *access.Recorder
	// audits 是审计规则命中计数（audit_hits.go），各入站的数据面共用。
	audits auditStore
	// ports 是进程级端口登记表：(端口, L4) → 占着它的入站 tag。tagPorts 是每个
	// 入站当前名下的全部键。都由 mu 保护，见 port_claims.go。
	ports    map[portKey]string
	tagPorts map[string][]portKey
	// owners 记每个入站属于哪个面板的哪个节点，只用于冲突文案（SetInboundOwner）。
	owners map[string]inboundOwner
	// retiredTraffic 是已退场入站（换代、删除、关停）还没交出去的流量，按 tag 记，
	// 下一次 GetTraffic 一并取走。由 mu 保护。
	retiredTraffic map[string][]core.UserTraffic
	meters         map[string]*meter.Writer
	drainChange    func(string, []string, bool)
	drainOnline    map[string]map[int64][]string
	// limiters 按面板作用域（tag 前缀）共用的按用户限速桶：同一面板的各入站共用一份，
	// 用户同时连多个入站也只有一个桶。由 mu 保护，见 limiter_scope.go。
	limiters map[string]*core.SpeedLimiters
	// quotas 按面板作用域共用的按用户连接数名额，见 conn_quota.go。由 mu 保护。
	quotas map[string]*connQuota
}

type nativeInbound struct {
	mu      sync.RWMutex
	spec    InboundSpec
	routing *core.Routing
	adapter Adapter
	speeds  *core.SpeedLimiters
	plane   *routedDataPlane
	runtime *Runtime
	// certs 是这一代登记的手填证书（InboundCertNotAfter 读）。
	certs   *base.FileCertSet
	retired bool
}

type routedDataPlane struct {
	mu      sync.RWMutex
	current *Runtime
	// tag 是这个入站的完整标签（多面板时带面板前缀），rec 是访问留证记录器（nil 为关闭）。
	tag string
	rec *access.Recorder
	// bw 是这个入站的总带宽令牌桶（node_bandwidth.go），nil = 不限。
	bw *nodeBandwidth
	// audits 是内核的审计计数（nil 为不计，只有不经 NativeCore 建的测试数据面）。
	audits *auditStore
	// quota 是本面板作用域的按用户连接数名额（conn_quota.go）。
	quota *connQuota
}

// recordAccess 在连接建立处记一笔访问：只做一次非阻塞入队，账号未知（UserID 为 0）不记。
func (p *routedDataPlane) recordAccess(meta route.Meta, sniffed string, destination M.Socksaddr, failed bool) {
	if p.rec == nil || meta.UserID <= 0 {
		return
	}
	host := strings.ToLower(meta.Domain)
	switch {
	case sniffed != "":
		// 嗅出的域名是客户端自己填的，可以伪造：留证以真实连的地址为主，嗅出的域名附在后面（目标筛选是包含匹配，两者都搜得到）
		host = sniffedAccessHost(meta, destination, sniffed)
	case host != "":
	case meta.IP.IsValid():
		host = meta.IP.String()
	default:
		host = strings.ToLower(destination.AddrString())
	}
	p.rec.Record(access.Key{UserID: meta.UserID, Src: meta.SourceIP, Inbound: p.tag, Host: host, Port: meta.Port, Network: meta.Network}, failed)
}

// sniffedAccessHost 是嗅探补了域名的连接留证的目标：「真实地址 sniffed:域名」，不超过面板 dst 列的 255 字符。
func sniffedAccessHost(meta route.Meta, destination M.Socksaddr, sniffed string) string {
	addr := strings.ToLower(destination.AddrString())
	if meta.IP.IsValid() {
		addr = meta.IP.String()
	}
	host := addr + " sniffed:" + sniffed
	return host[:min(len(host), 255)]
}

func (p *routedDataPlane) currentRuntime() *Runtime {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.current
}

func (p *routedDataPlane) swap(next *Runtime) *Runtime {
	p.mu.Lock()
	old := p.current
	p.current = next
	p.mu.Unlock()
	return old
}

// SelectRoute 报告 meta 按当前路由会走哪个出站，以及分流为域名目标做过的解析；还没有生效的运行时就 ok=false
// （UDP 按目标复查路由用）。meta 没装 ResolveIP 时装阻塞的按需解析，等多久随 ctx（hy2 / TUIC 的复查在会话自己的
// 上行 goroutine 里，传会话的 ctx）；SS 的读循环自己装只查缓存的。
func (p *routedDataPlane) SelectRoute(ctx context.Context, meta route.Meta) (string, *outbound.Routed, bool) {
	p.mu.RLock()
	r := p.current
	p.mu.RUnlock()
	if r == nil {
		return "", nil, false
	}
	if r.plainMatch(&meta) { // 同 Runtime.route，展开在这里：逐包复查的热路径少一层调用、少拷一次 Meta
		return r.engine.Match(meta), nil, true
	}
	tag, _, routed := r.routeResolving(ctx, meta)
	return tag, routed, true
}

func (p *routedDataPlane) DialTCP(ctx context.Context, meta route.Meta, destination M.Socksaddr) (net.Conn, error) {
	p.mu.RLock()
	r := p.current
	p.mu.RUnlock()
	if r == nil {
		return nil, fmt.Errorf("入站路由 runtime 尚未就绪")
	}
	// 连接数名额最先占（conn_quota.go），要嗅探的也在嗅探之前占：超限当场拒，不进嗅探包装（包装里异步失败会让
	// 已收下的字节照计流量、让 UDP 会话把这个目标当写错误收掉整条会话）。名额由 dialWith 挂到上游租约上归还，
	// 没建成上游就关掉的由嗅探包装的 Close 归还（sniffGate.release）。
	release, ok := p.quota.acquire(meta.UserID)
	if !ok {
		return nil, errConnLimit
	}
	// 规则用得上嗅探信息时先嗅探再拨号（sniff_conn.go）：选出站、审计计数、访问留证、套总带宽都在拨号时按补全后的
	// meta 做，总带宽套在真上游上，嗅探包装保持最外层（转发能看到 DirectStream）。
	if p.sniffs(r, meta) {
		c := newSniffConn(ctx, meta, destination, func(ctx context.Context, sniffed route.Meta) (net.Conn, error) {
			// 嗅探期间分流可能热换，旧的 runtime 已经关了（出站集合关掉后什么都拨不出去）：按拨号这一刻的 runtime 拨
			cur := p.currentRuntime()
			if cur == nil {
				return nil, fmt.Errorf("入站路由 runtime 尚未就绪")
			}
			m, ctx := dialMeta(ctx, cur, meta, sniffed)
			return p.dialWith(ctx, cur, m, sniffedDomain(meta, m), destination, release)
		})
		c.release = release
		return c, nil
	}
	return p.dialWith(ctx, r, meta, "", destination, release)
}

// dialWith 按 meta 在 r 上选出站（Runtime.route：同时拿到审计编号与按需解析的结果，解析随 ctx 交给出站）、计审计命中、拨号、访问留证，上游套节点总带宽。
// sniffed 是嗅探补进 meta 的域名（没补时为空，见 recordAccess）。release 是调用方已占的连接数名额（可为 nil）。
func (p *routedDataPlane) dialWith(ctx context.Context, r *Runtime, meta route.Meta, sniffed string, destination M.Socksaddr, release func()) (net.Conn, error) {
	tag, audit, routed := r.route(ctx, meta)
	p.countAudit(meta.UserID, audit)
	ctx = outbound.WithRouted(ctx, routed)
	// 名额随上游连接的出站租约归还（outbound.WithCloseHook），建上游失败当场还。
	conn, err := r.dialTag(outbound.WithCloseHook(ctx, release), tag, meta.UserID, destination)
	if err != nil && release != nil {
		release()
	}
	p.recordAccess(meta, sniffed, destination, err != nil)
	return limitTCP(conn, p.bw), base.MarkConnError(base.ConnErrUpstream, err)
}

func (p *routedDataPlane) ListenUDP(ctx context.Context, meta route.Meta, destination M.Socksaddr) (net.PacketConn, error) {
	p.mu.RLock()
	r := p.current
	p.mu.RUnlock()
	if r == nil {
		return nil, fmt.Errorf("入站路由 runtime 尚未就绪")
	}
	release, ok := p.quota.acquire(meta.UserID) // 同 DialTCP：嗅探之前占
	if !ok {
		return nil, errConnLimit
	}
	// UDP 同样按需嗅探 QUIC（sniff_packet.go，口径同 DialTCP 的 sniffs）；会话的逐包路由复查按嗅探后实际走的出站
	// （udpRouteGuard.follow）。
	if p.sniffs(r, meta) {
		// 调用方 ctx 里的分流解析（hy2 / TUIC、SS 建会话时按嗅探前的 meta 判的）只在建上游时给分流复用，免得再问一次
		// DNS；包装自己发包按租约记下的那份（嗅探后那次分流的，也交回给包装，见 routedMeta）。嗅探后命中的规则可能
		// 不同（「quic + IP 段 → 直连」），带着嗅探前那份发，会发往段外的地址。
		first := outbound.RoutedFrom(ctx, meta.Domain)
		c := newSniffPacketConn(outbound.WithoutRouted(ctx), meta, func(ctx context.Context, sniffed route.Meta) (net.PacketConn, *outbound.Routed, error) {
			cur := p.currentRuntime()
			if cur == nil {
				return nil, nil, fmt.Errorf("入站路由 runtime 尚未就绪")
			}
			m, ctx := dialMeta(outbound.WithRouted(ctx, first), cur, meta, sniffed)
			return p.listenWith(ctx, cur, m, sniffedDomain(meta, m), destination, release)
		})
		c.release = release
		return c, nil
	}
	conn, _, err := p.listenWith(ctx, r, meta, "", destination, release)
	return conn, err
}

// listenWith 是 UDP 的 dialWith，另外交回分流的解析（嗅探包装记下它，见 sniffPacketConn.routedMeta）。
func (p *routedDataPlane) listenWith(ctx context.Context, r *Runtime, meta route.Meta, sniffed string, destination M.Socksaddr, release func()) (net.PacketConn, *outbound.Routed, error) {
	tag, audit, routed := r.route(ctx, meta)
	p.countAudit(meta.UserID, audit)
	ctx = outbound.WithRouted(ctx, routed) // 租约记下它，会话之后发往同一个名字的包也用这份（outbound.Set.ListenUDP）
	// 名额随上游连接的出站租约归还（outbound.WithCloseHook），建上游失败当场还。
	conn, err := r.listenTag(outbound.WithCloseHook(ctx, release), tag, meta.UserID, destination)
	if err != nil && release != nil {
		release()
	}
	p.recordAccess(meta, sniffed, destination, err != nil)
	return limitUDP(conn, p.bw), routed, base.MarkConnError(base.ConnErrUpstream, err)
}

// NeedsSniff 报告发往 meta 的 UDP 包值不值得嗅探（UDP 会话换目标时的逐包复查用，见 udp_route_guard.go）。
func (p *routedDataPlane) NeedsSniff(meta route.Meta) bool {
	r := p.currentRuntime()
	return r != nil && r.NeedsSniff(meta)
}

// NewNativeCoreWithLogger 是生产入口：main.go 把 installLogger 装好的 logger 直接传进来，
// 入站连接失败与进程其余日志同级别、同格式、同一个出口。log 为 nil 时用 slog.Default()。
func NewNativeCoreWithLogger(registry *AdapterRegistry, log *slog.Logger) *NativeCore {
	if registry == nil {
		registry = NewDefaultAdapterRegistry()
	}
	if log == nil {
		log = slog.Default()
	}
	return &NativeCore{
		registry:   registry,
		inbounds:   make(map[string]*nativeInbound),
		desired:    make(map[string]uint64),
		applyTag:   make(map[string]*sync.Mutex),
		connErrors: newConnErrorLogSink(log, connErrorLogBurst, connErrorLogWindow),
		ports:      make(map[portKey]string),
		tagPorts:   make(map[string][]portKey),
		owners:     make(map[string]inboundOwner),

		retiredTraffic: make(map[string][]core.UserTraffic),
	}
}

// adapterHooks 是两处 adapter.Start（新起与回滚恢复）共用的钩子装配，
// 保证恢复出来的旧入站同样有失败观测，不会因为走了回滚分支就重新变哑。
func (c *NativeCore) adapterHooks(plane DataPlane, certs *base.FileCertSet) AdapterHooks {
	return AdapterHooks{DataPlane: plane, OnConnError: c.connErrors.Report, Certs: c.certs, FileCerts: certs, RealityDestDial: c.realityDestDial}
}

// InboundCertNotAfter 返回入站 tag 正在用的手填证书的到期时间（到了检查间隔先查一次文件，同握手）；
// 入站没发布、已退场或不用手填证书时返回 false。
func (c *NativeCore) InboundCertNotAfter(tag string) (time.Time, bool) {
	c.mu.RLock()
	in := c.inbounds[tag]
	c.mu.RUnlock()
	if in == nil {
		return time.Time{}, false
	}
	in.mu.RLock()
	retired, certs := in.retired, in.certs
	in.mu.RUnlock()
	if retired || certs == nil {
		return time.Time{}, false
	}
	return certs.NotAfter()
}

// SetCertSource 装配自动申请证书的来源（main 在装第一个入站之前调用一次，之后不再改）。
func (c *NativeCore) SetCertSource(src core.CertSource) { c.certs = src }

// SetRealityDestDial 换掉 REALITY 拨 dest 的拨号函数（缺省只连公网、不连本机），在 Start 之前调用。
// 只给进程内嵌入 NativeCore 的测试工具用（subscription-e2e 的本地 TLS 站点在回环上）；
// pandora-native 不调用，面板配置也到不了这里。
func (c *NativeCore) SetRealityDestDial(dial RealityDialContext) { c.realityDestDial = dial }

// SetAccessRecorder 装配访问留证记录器（main 在装第一个入站之前调用一次，之后不再改；传 nil 即关闭）。
func (c *NativeCore) SetAccessRecorder(r *access.Recorder) { c.access = r }

var _ core.Core = (*NativeCore)(nil)

func (c *NativeCore) Type() string { return "pandora-native" }

// InboundReady verifies that tag still points at a published, non-retired
// native generation with all runtime resources attached. It intentionally
// does not perform external loopback traffic: that belongs to the separate
// protocol interoperability gate and must not turn the periodic health path
// into synthetic user traffic.
func (c *NativeCore) InboundReady(tag string) error {
	c.mu.RLock()
	started, closed := c.started, c.closed
	in := c.inbounds[tag]
	c.mu.RUnlock()
	if !started || closed {
		return fmt.Errorf("native core is not serving")
	}
	if in == nil {
		return fmt.Errorf("inbound %q is not published", tag)
	}
	in.mu.RLock()
	defer in.mu.RUnlock()
	if in.retired {
		return fmt.Errorf("inbound %q is retired", tag)
	}
	if in.adapter == nil || in.runtime == nil || in.plane == nil {
		return fmt.Errorf("inbound %q runtime is incomplete", tag)
	}
	return nil
}

// CapabilityReport exposes the immutable protocol contract without exposing
// adapter instances. It is safe to call before
// Start and is intended for panel/node negotiation and diagnostics.
func (c *NativeCore) CapabilityReport() NativeCapabilityReport {
	return BuildNativeCapabilityReport()
}

func (c *NativeCore) Start(ctx context.Context) error {
	if ctx == nil {
		return fmt.Errorf("启动 context 不能为空")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("原生内核已关闭")
	}
	if c.started {
		return nil
	}
	c.ctx = ctx
	c.started = true
	return nil
}

// Close 关停全部入站。需要最后一轮流量的调用方用 CloseAndDrainTraffic。
// 入站全部关完再收日志出口，关闭过程中的最后几条失败也能进摘要。
func (c *NativeCore) Close() error {
	_, err := c.CloseAndDrainTraffic()
	return err
}

func (c *NativeCore) AddInbound(cfg *core.InboundConfig) error {
	return c.applyInbound(cfg, nil, nil)
}

func (c *NativeCore) ApplyInbound(cfg *core.InboundConfig, routing *core.Routing) error {
	return c.applyInbound(cfg, routing, nil)
}

// ApplyInboundWithUsers 同 ApplyInbound，但先把 users 装进新适配器、再开始 accept
// （startup_users.go）：冷启动与入站重建时不再有「监听开了、名单还是空的」窗口。
func (c *NativeCore) ApplyInboundWithUsers(cfg *core.InboundConfig, routing *core.Routing, users []core.User) error {
	return c.applyInbound(cfg, routing, users)
}

func (c *NativeCore) applyInbound(cfg *core.InboundConfig, routing *core.Routing, users []core.User) error {
	if cfg == nil {
		return fmt.Errorf("入站配置不能为空")
	}
	if cfg.Tag == "" {
		return fmt.Errorf("入站缺少 tag")
	}
	tagLock := c.inboundApplyLock(cfg.Tag)
	tagLock.Lock()
	defer tagLock.Unlock()
	if cfg.Port < 1 || cfg.Port > 65535 {
		return fmt.Errorf("入站 %s 端口 %d 无效", cfg.Tag, cfg.Port)
	}
	c.mu.RLock()
	started, closed := c.started, c.closed
	c.mu.RUnlock()
	if closed || !started {
		return fmt.Errorf("原生内核尚未启动或已关闭")
	}

	// 端口先到先得：别的入站占着这些端口键就不启动，也不碰占着的那个。
	// 放在构造适配器之前，节点按退避重试时每次的代价只是一次查表。
	keys := inboundPortKeys(cfg)
	c.mu.RLock()
	_, previousExists := c.inbounds[cfg.Tag]
	// 跨代设备表和带宽桶只绑定在交接时的适配器和数据面上。重建会绕过两项限制，
	// 所以在预装名单、修改连接配额之前拒绝替换，等排空结束由节点重试。
	if previousExists && c.drainChange != nil {
		c.mu.RUnlock()
		return &core.ConfigApplyError{Err: fmt.Errorf("旧代排空期间不能替换入站 %q", cfg.Tag), PreviousPreserved: true}
	}
	conflict := c.portConflictLocked(keys, cfg.Tag)
	c.mu.RUnlock()
	if conflict != nil {
		return &core.ConfigApplyError{Err: conflict, PreviousPreserved: previousExists}
	}

	// Validate the entire candidate before advancing desired. Otherwise a
	// malformed later update can supersede a valid generation still starting.
	spec := InboundSpec{Config: *cfg}
	adapter, err := c.registry.New(spec)
	if err != nil {
		return &core.ConfigApplyError{Err: err, PreviousPreserved: previousExists}
	}
	speeds := c.shareLimiters(adapter, cfg)
	c.bindMeter(adapter, cfg.Tag)
	// 名单装不上（某个用户凭据格式不对之类）不挡入站本身：与原先「装完入站再
	// 同步用户」失败时一样，入站照起、名单留给下一轮同步，错误单独交回。
	usersErr := preloadUsers(adapter, users)
	c.connQuotaFor(cfg.Tag).setUsers(users)
	// Compile the complete routing generation before touching the old listener.
	// A malformed route must not turn a configuration update into an outage.
	runtime, err := Build(routing)
	if err != nil {
		_ = adapter.Close()
		return &core.ConfigApplyError{Err: err, PreviousPreserved: previousExists}
	}
	c.mu.Lock()
	if c.closed || !c.started {
		c.mu.Unlock()
		_ = runtime.Close()
		_ = adapter.Close()
		return fmt.Errorf("native core is not started or is closed")
	}
	// 再查一次并登记：上面查表到这里之间，别的入站可能抢先登记了同一个键。
	if conflict := c.portConflictLocked(keys, cfg.Tag); conflict != nil {
		c.mu.Unlock()
		_ = runtime.Close()
		_ = adapter.Close()
		return &core.ConfigApplyError{Err: conflict, PreviousPreserved: previousExists}
	}
	// 先登记新端口键，起来之后才释放旧端口键（换端口时旧键在新入站就绪前仍归本入站）。
	oldKeys, hadOldKeys := c.tagPorts[cfg.Tag]
	for _, k := range keys {
		c.ports[k] = cfg.Tag
	}
	c.seq++
	spec.Generation = c.seq
	c.desired[cfg.Tag] = spec.Generation
	ctx := c.ctx
	c.mu.Unlock()

	// 替换同一个 tag 之前必须先把旧入站关掉。
	//
	// 这里原本是「先起新的，成功了再关旧的」——听上去更稳，实际上根本
	// 起不来：两个 socket 不能 bind 同一个地址，而我们没有开
	// SO_REUSEPORT（对 UDP 也不该开，内核会在两个 socket 之间分发包，
	// 同一条会话的报文可能被丢给正在退场的那个实例）。
	//
	// 症状是管理员在面板改一次节点配置，节点端拉到新配置、bind 失败、
	// 整个入站就没了，直到有人手动重启服务。改配置变成一次事故。
	//
	// 代价是中间有个毫秒级的空窗：旧的已关、新的没起。这个代价换的是
	// 「改配置能生效」，值得。空窗期内新连接会被拒，已建立的连接由旧
	// 入站的 Close 负责收尾。
	c.mu.Lock()
	previous := c.inbounds[cfg.Tag]
	delete(c.inbounds, cfg.Tag)
	c.mu.Unlock()
	if previous != nil {
		_ = closeNativeInbound(previous)
		c.stashRetiredTraffic(cfg.Tag, previous)
	}

	plane := &routedDataPlane{current: runtime, tag: cfg.Tag, rec: c.access, bw: newNodeBandwidth(cfg), audits: &c.audits, quota: c.connQuotaFor(cfg.Tag)}
	certs := &base.FileCertSet{}
	if err := adapter.Start(ctx, spec, c.adapterHooks(plane, certs)); err != nil {
		_ = runtime.Close()
		_ = adapter.Close()
		startErr := fmt.Errorf("启动原生协议 %s: %w", cfg.Protocol, asExternalPortInUse(keys, err))
		if previous == nil {
			// 没有旧入站可回退：这个 tag 名下不该再留任何登记。
			c.mu.Lock()
			c.releasePortsLocked(cfg.Tag, keys, nil)
			if hadOldKeys {
				c.releasePortsLocked(cfg.Tag, oldKeys, nil)
			}
			delete(c.tagPorts, cfg.Tag)
			c.mu.Unlock()
			return startErr
		}
		restored, restoreErr := c.restoreInbound(ctx, previous, spec.Generation)
		if restoreErr != nil {
			// 新旧都没起来：这个入站已不在服务，名下的端口键一并让出。
			c.mu.Lock()
			c.releasePortsLocked(cfg.Tag, keys, nil)
			if hadOldKeys {
				c.releasePortsLocked(cfg.Tag, oldKeys, nil)
			}
			delete(c.tagPorts, cfg.Tag)
			c.mu.Unlock()
			return errors.Join(startErr, fmt.Errorf("restore previous inbound: %w", restoreErr))
		}
		c.mu.Lock()
		if !c.closed && c.desired[cfg.Tag] == spec.Generation {
			c.inbounds[cfg.Tag] = restored
			// 旧入站回来了：保留旧端口键，让出刚登记的新端口键。
			c.releasePortsLocked(cfg.Tag, keys, oldKeys)
			c.mu.Unlock()
			return &core.ConfigApplyError{Err: startErr, PreviousPreserved: true}
		}
		c.mu.Unlock()
		_ = closeNativeInbound(restored)
		return startErr
	}

	if usersErr == nil {
		usersErr = postloadUsers(adapter, users)
	}
	newInbound := &nativeInbound{
		spec: spec, routing: routing, adapter: adapter, speeds: speeds, plane: plane, runtime: runtime, certs: certs,
	}
	c.mu.Lock()
	if c.closed || c.desired[cfg.Tag] != spec.Generation {
		c.mu.Unlock()
		_ = closeNativeInbound(newInbound)
		return fmt.Errorf("inbound %q start was superseded or core closed", cfg.Tag)
	}
	// 并发替换时，晚到的那次可能在我们 Start 期间又塞了一个进来。
	// 上面的 generation 检查已经挡住了「我们是旧的」这种情况，这里
	// 兜住剩下的：真有残留就关掉，不能泄漏一个还在监听的 socket。
	stale := c.inbounds[cfg.Tag]
	c.inbounds[cfg.Tag] = newInbound
	if hadOldKeys {
		c.releasePortsLocked(cfg.Tag, oldKeys, keys)
	}
	c.tagPorts[cfg.Tag] = keys
	c.mu.Unlock()
	if stale != nil {
		_ = closeNativeInbound(stale)
		c.stashRetiredTraffic(cfg.Tag, stale)
	}
	if usersErr != nil {
		return &UsersPreloadError{Err: usersErr}
	}
	return nil
}

func (c *NativeCore) inboundApplyLock(tag string) *sync.Mutex {
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	lock := c.applyTag[tag]
	if lock == nil {
		lock = &sync.Mutex{}
		c.applyTag[tag] = lock
	}
	return lock
}

func (c *NativeCore) restoreInbound(ctx context.Context, previous *nativeInbound, generation uint64) (*nativeInbound, error) {
	spec := previous.spec
	spec.Generation = generation
	adapter, err := c.registry.New(spec)
	if err != nil {
		return nil, err
	}
	speeds := c.shareLimiters(adapter, &spec.Config)
	c.bindMeter(adapter, spec.Config.Tag)
	runtime, err := Build(previous.routing)
	if err != nil {
		_ = adapter.Close()
		return nil, err
	}
	plane := &routedDataPlane{current: runtime, tag: spec.Config.Tag, rec: c.access, bw: newNodeBandwidth(&spec.Config), audits: &c.audits, quota: c.connQuotaFor(spec.Config.Tag)}
	certs := &base.FileCertSet{}
	if err := adapter.Start(ctx, spec, c.adapterHooks(plane, certs)); err != nil {
		_ = runtime.Close()
		_ = adapter.Close()
		return nil, err
	}
	return &nativeInbound{
		spec: spec, routing: previous.routing, adapter: adapter, speeds: speeds, plane: plane, runtime: runtime, certs: certs,
	}, nil
}

func (c *NativeCore) DelInbound(tag string) error {
	c.notifyDrain(tag, nil, true)
	tagLock := c.inboundApplyLock(tag)
	tagLock.Lock()
	defer tagLock.Unlock()
	c.mu.Lock()
	// Invalidate an adapter that is still starting before removing the
	// currently published generation.
	c.seq++
	c.desired[tag] = c.seq
	in := c.inbounds[tag]
	delete(c.inbounds, tag)
	if keys, ok := c.tagPorts[tag]; ok {
		c.releasePortsLocked(tag, keys, nil)
		delete(c.tagPorts, tag)
	}
	c.mu.Unlock()
	if in == nil {
		return nil
	}
	err := closeNativeInbound(in)
	c.stashRetiredTraffic(tag, in)
	return err
}

func (c *NativeCore) AddUsers(tag string, users []core.User) error {
	in, err := c.getInbound(tag)
	if err != nil {
		return err
	}
	quota := c.connQuotaFor(tag) // 在 in.mu 之外取：connQuotaFor 拿 c.mu
	in.mu.RLock()
	if in.retired {
		in.mu.RUnlock()
		return fmt.Errorf("入站 %q 已退役", tag)
	}
	// 先写上限再让适配器认人：反过来，认到用户与写上限之间连上来的连接不受限。
	quota.setUsers(users)
	err = in.adapter.AddUsers(users)
	in.mu.RUnlock()
	if err != nil {
		return err
	}
	return nil
}

func (c *NativeCore) UpsertUsers(tag string, users []core.User) error {
	for _, u := range users {
		if u.SpeedLimit > 0 || u.DeviceLimit > 0 {
			c.notifyDrain(tag, []string{u.UUID}, false)
		}
	}
	in, err := c.getInbound(tag)
	if err != nil {
		return err
	}
	quota := c.connQuotaFor(tag) // 在 in.mu 之外取：connQuotaFor 拿 c.mu
	in.mu.RLock()
	if in.retired {
		in.mu.RUnlock()
		return fmt.Errorf("入站 %q 已退役", tag)
	}
	// 先写上限再让适配器认人：反过来，认到用户与写上限之间连上来的连接不受限。
	quota.setUsers(users)
	err = in.adapter.UpsertUsers(users)
	in.mu.RUnlock()
	return err
}

func (c *NativeCore) DelUsers(tag string, uuids []string) error {
	c.notifyDrain(tag, uuids, false)
	in, err := c.getInbound(tag)
	if err != nil {
		return err
	}
	in.mu.RLock()
	if in.retired {
		in.mu.RUnlock()
		return fmt.Errorf("入站 %q 已退役", tag)
	}
	err = in.adapter.DelUsers(uuids)
	in.mu.RUnlock()
	if err != nil {
		return err
	}
	return nil
}

// GetTraffic 取出并清零 tag 的流量增量，连同这个 tag 已退场入站（换代、删除）
// 还没交出去的那部分。入站不在、但有退场流量时照样交出，不报错。
func (c *NativeCore) GetTraffic(tag string) ([]core.UserTraffic, error) {
	c.mu.Lock()
	retired := c.takeRetiredTrafficLocked(tag)
	in := c.inbounds[tag]
	c.mu.Unlock()
	if in == nil {
		if len(retired) > 0 {
			return retired, nil
		}
		return nil, fmt.Errorf("入站 %q 不存在", tag)
	}
	in.mu.RLock()
	defer in.mu.RUnlock()
	if in.retired {
		if len(retired) > 0 {
			return retired, nil
		}
		return nil, fmt.Errorf("入站 %q 已退役", tag)
	}
	live, err := in.adapter.SnapshotTraffic()
	if err != nil {
		// 退场流量放回去，别因为这一次读失败把它丢了。
		if len(retired) > 0 {
			c.mu.Lock()
			c.retiredTraffic[tag] = append(retired, c.retiredTraffic[tag]...)
			c.mu.Unlock()
		}
		return nil, err
	}
	return append(retired, live...), nil
}

func (c *NativeCore) OnlineIPs(tag string) map[int64][]string {
	in, err := c.getInbound(tag)
	if err != nil {
		return nil
	}
	in.mu.RLock()
	defer in.mu.RUnlock()
	if in.retired {
		return nil
	}
	return c.mergeOnline(tag, in.adapter.OnlineIPs())
}

func (c *NativeCore) SetRouting(tag string, cfg *core.Routing) error {
	in, err := c.getInbound(tag)
	if err != nil {
		return err
	}
	next, err := Build(cfg)
	if err != nil {
		return err
	}
	in.mu.Lock()
	if in.retired {
		in.mu.Unlock()
		_ = next.Close()
		return fmt.Errorf("入站 %q 已退役", tag)
	}
	// 当前这一代归入站所有：关入站（closeNativeInbound）关的是它，入站重建失败时按 routing 恢复的也是它。
	// 只换 plane 的话，删除、重建、停机都只关最初那一代，热换上来的这一代连同出站组的检查循环一直留着。
	old := in.plane.swap(next)
	in.runtime, in.routing = next, cfg
	in.mu.Unlock()
	if old != nil {
		return old.Close()
	}
	return nil
}

func closeNativeInbound(in *nativeInbound) error {
	if in == nil {
		return nil
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.retired {
		return nil
	}
	in.retired = true
	// 先叫醒在等总带宽令牌的读写，免得它们拖住下面限时关闭适配器。
	if in.plane != nil {
		in.plane.bw.close()
	}
	var first error
	// 限时：转发挂住的连接不能让换配置、停机卡死在旧适配器的 WaitGroup 上。
	if err := closeAdapterBounded(in.adapter); err != nil {
		first = err
	}
	if err := in.runtime.Close(); err != nil && first == nil {
		first = err
	}
	return first
}

func (c *NativeCore) getInbound(tag string) (*nativeInbound, error) {
	c.mu.RLock()
	in := c.inbounds[tag]
	c.mu.RUnlock()
	if in == nil {
		return nil, fmt.Errorf("入站 %q 不存在", tag)
	}
	return in, nil
}
