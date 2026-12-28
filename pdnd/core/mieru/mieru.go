// Package mieru 用 mieru 协议提供入站。
//
// mieru 与其他协议差别很大，不走 NativeCore 通用的入站适配写法：
// 它自带监听器，把已认证的连接连同一个 socks5 请求一起交出来，转发由调用方做。
// 好处是集成面很窄。转发的去向：kernel/mieru.go 经 SetTransport
// 注入 NativeCore 的 DataPlane，TCP 与 UDP 都走 NativeCore 的路由与出站；
// 没有注入 Transport 时拒绝转发（ErrNoTransport），不直接拨号。
//
// 这里绕过了 mieru 的 apis/server 门面，直接持有底层的 protocol.Mux。
// 原因只有一个：apis/server 没有暴露运行时改用户的能力，用它就只能
// 「停掉重建」，一个用户到期会踢掉这台节点上所有人。而底层的
// Mux.SetServerUsers 明确支持热更新 —— 已有连接不受影响，新连接自动用新表。
// 代价是要自己复制一遍 apis/server.Start 的组装逻辑（就是下面 Start 里那几行），
// 换来的是几百个在线用户不会因为别人的订阅到期而掉线。
//
// 许可证：mieru 为 GPL-3.0，不给 pandora-native 增加新的约束（本模块整体已按 GPL-3.0 分发）。
package mieru

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	apicommon "github.com/enfein/mieru/v3/apis/common"
	"github.com/enfein/mieru/v3/apis/constant"
	"github.com/enfein/mieru/v3/apis/model"
	"github.com/enfein/mieru/v3/apis/trafficpattern"
	"github.com/enfein/mieru/v3/pkg/appctl/appctlcommon"
	"github.com/enfein/mieru/v3/pkg/appctl/appctlpb"
	mcommon "github.com/enfein/mieru/v3/pkg/common"
	"github.com/enfein/mieru/v3/pkg/protocol"
	"github.com/enfein/mieru/v3/pkg/sockopts"
	"google.golang.org/protobuf/proto"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/core/counter"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// Transport 是 mieru 入站的出站契约，由 NativeCore 注入；协议解码归 mieru，
// 路由与计数留在 NativeCore 的 DataPlane。
type Transport interface {
	DialTCP(context.Context, route.Meta, M.Socksaddr) (net.Conn, error)
	ListenUDP(context.Context, route.Meta, M.Socksaddr) (net.PacketConn, error)
}

// 已认证连接被拒的两种原因，经 SetConnErrorHandler 交出去。
// kernel/mieru.go 据此把失败归到 auth / limit 两类。
var (
	ErrUserRevoked = errors.New("mieru user is no longer active")
	ErrDeviceLimit = errors.New("mieru device limit")
	// ErrNoTransport 表示未注入 Transport，拒绝转发（只由 NativeCore 托管，出站必须经 DataPlane）。
	ErrNoTransport = errors.New("mieru inbound has no transport")
)

// Inbound 是一个 mieru 入站。
type Inbound struct {
	tag  string
	port int
	// listenIP 是监听地址（配置文档的 listen_ip），空串即全部地址。
	listenIP string
	proto    appctlpb.TransportProtocol
	log      *slog.Logger
	users    *counter.Table
	stats    *counter.Registry
	online   *counter.OnlineTracker
	// limiters 按用户限速。Mieru 的双向拷贝在上游库内部，插不进搬运层，
	// 只能把连接包一层——和流量计数走的是同一条路子。
	limiters core.SpeedLimiters
	// listenFactory 是底层 TCP 监听工厂，缺省与上游 NewMux 内置的那一个
	// 相同（net.ListenConfig + mieru 的 SO_REUSEADDR/PORT 控制）。Start 把它
	// 包成 retryListenerFactory 再交给 mux；单测替换它来注入会报 EMFILE 的监听器。
	listenFactory apicommon.StreamListenerFactory

	// live 是按用户（UUID）登记的在途连接：用户被移出名单时逐条关掉。
	liveMu sync.Mutex
	live   map[string]map[net.Conn]struct{}

	mu        sync.Mutex
	mux       *protocol.Mux
	transport Transport
	onConnErr func(net.Addr, error)
	cancel    context.CancelFunc
	started   bool
}

// SetListenIP 设监听地址，要在 Start 之前调；空串即全部地址。
func (h *Inbound) SetListenIP(ip string) {
	h.mu.Lock()
	h.listenIP = ip
	h.mu.Unlock()
}

func (h *Inbound) SetTransport(transport Transport) {
	h.mu.Lock()
	h.transport = transport
	h.mu.Unlock()
}

// SetConnErrorHandler 注册已认证连接的失败出口：读请求失败、用户已失效、
// 设备数到上限、命令不支持、拨目标失败。NativeCore 托管时由 kernel/mieru.go
// 接到 AdapterHooks.OnConnError；没注册时只走本包日志。
//
// 认证本身（首包解密）在 mieru 的 mux 内部，失败是静默丢弃，这是协议抗探测
// 的设计，这里看不到。
func (h *Inbound) SetConnErrorHandler(fn func(remote net.Addr, err error)) {
	h.mu.Lock()
	h.onConnErr = fn
	h.mu.Unlock()
}

func (h *Inbound) reportConnError(remote net.Addr, err error) {
	h.mu.Lock()
	fn := h.onConnErr
	h.mu.Unlock()
	if fn != nil && err != nil {
		fn(remote, err)
	}
}

func New(tag string, port int, transport string, log *slog.Logger) *Inbound {
	p := appctlpb.TransportProtocol_TCP
	if transport == "UDP" || transport == "udp" {
		p = appctlpb.TransportProtocol_UDP
	}
	return &Inbound{
		tag: tag, port: port, proto: p,
		log:           log.With("inbound", tag, "protocol", "mieru"),
		users:         counter.NewTable(),
		stats:         counter.NewRegistry(),
		online:        counter.NewOnlineTracker(),
		listenFactory: &net.ListenConfig{Control: sockopts.DefaultListenerControl()},
	}
}

func (h *Inbound) Traffic() []core.UserTraffic { return h.stats.Drain() }
func (h *Inbound) Online() map[int64][]string  { return h.online.Snapshot() }

// AddUsers / DelUsers 都是热更新，不重建监听、不断开已有连接。
func (h *Inbound) AddUsers(users []core.User) error {
	// Table.Add historically ignored empty identities. Reject the whole batch
	// first so a panel sync cannot report success while silently publishing only
	// a prefix of its requested users.
	for _, user := range users {
		if strings.TrimSpace(user.UUID) == "" {
			return fmt.Errorf("mieru user %d uuid is required", user.ID)
		}
	}
	if added := h.users.Add(users); len(added) == 0 {
		return nil
	}
	return h.applyUsers()
}

func (h *Inbound) UpsertUsers(users []core.User) error {
	for _, user := range users {
		if strings.TrimSpace(user.UUID) == "" {
			return fmt.Errorf("mieru user %d uuid is required", user.ID)
		}
	}
	if updated := h.users.Upsert(users); len(updated) == 0 {
		return nil
	}
	return h.applyUsers()
}

func (h *Inbound) DelUsers(uuids []string) error {
	gone := h.users.Del(uuids)
	if len(gone) == 0 {
		return nil
	}
	err := h.applyUsers()
	// 先删表、再踢线：已有会话随之断开（删用户即断线）。
	h.kick(gone)
	return err
}

// track 登记一条已认证连接；返回的函数注销它。
func (h *Inbound) track(uuid string, conn net.Conn) func() {
	h.liveMu.Lock()
	if h.live == nil {
		h.live = make(map[string]map[net.Conn]struct{})
	}
	set := h.live[uuid]
	if set == nil {
		set = make(map[net.Conn]struct{})
		h.live[uuid] = set
	}
	set[conn] = struct{}{}
	h.liveMu.Unlock()
	return func() {
		h.liveMu.Lock()
		if set := h.live[uuid]; set != nil {
			delete(set, conn)
			if len(set) == 0 {
				delete(h.live, uuid)
			}
		}
		h.liveMu.Unlock()
	}
}

// kick 关掉这些用户的全部在途连接（锁外关）。
func (h *Inbound) kick(uuids []string) {
	var victims []net.Conn
	h.liveMu.Lock()
	for _, uuid := range uuids {
		for conn := range h.live[uuid] {
			victims = append(victims, conn)
		}
		delete(h.live, uuid)
	}
	h.liveMu.Unlock()
	for _, conn := range victims {
		_ = conn.Close()
	}
}

// applyUsers 把当前用户表推给 mux。
//
// mux 只更新用户表；被删用户已建立的会话由 DelUsers 里的 kick 逐条关掉
// （用户定的「到期立即停」），不抖动其他人的连接。
func (h *Inbound) applyUsers() error {
	h.mu.Lock()
	if h.mux == nil {
		// 还没起来 —— 多半是首批用户刚到。mux.Start 拒绝空用户表，
		// 所以监听只能推迟到这一刻
		h.mu.Unlock()
		return h.Start()
	}
	h.mux.SetServerUsers(h.pbUsers())
	h.mu.Unlock()
	return nil
}

func (h *Inbound) pbUsers() map[string]*appctlpb.User {
	list := h.users.Snapshot()
	users := make([]*appctlpb.User, 0, len(list))
	for _, u := range list {
		// 用户名与密码同为 UUID：面板只下发一个身份字段
		users = append(users, &appctlpb.User{
			Name:     proto.String(u.UUID),
			Password: proto.String(u.UUID),
		})
	}
	return appctlcommon.UserListToMap(users)
}

// Start 组装并启动 mux。
//
// 这几行是 apis/server.Start 的等价实现 —— 唯一的区别是 mux 留在我们手里，
// 因而随后可以调 SetServerUsers。
//
// 用户表为空时不启动：mieru 拒绝没有用户的配置。启动因此是「懒」的，
// 由第一次用户同步触发；此后的增删就都是热更新了。
func (h *Inbound) Start() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.started {
		return nil
	}
	if h.users.Count() == 0 {
		// mux.Start 对空用户表直接报 "no user found"，
		// 这里静默等着 —— 首批用户同步过来时 applyUsers 会回调进来
		return nil
	}

	pattern, err := trafficpattern.NewConfig(nil)
	if err != nil {
		return fmt.Errorf("构建流量模式: %w", err)
	}
	// 监听地址空串即所有地址，与上游 apis/server.Start 相同（v3.37 起该函数多了监听 IP 参数）
	endpoints, err := appctlcommon.AddrPortToUnderlayProperties(h.listenIP,
		[]*appctlpb.PortBinding{{
			Port:     proto.Int32(int32(h.port)),
			Protocol: h.proto.Enum(),
		}}, mcommon.DefaultMTU)
	if err != nil {
		return fmt.Errorf("解析端口绑定: %w", err)
	}

	mux := protocol.NewMux(false)
	mux.SetTrafficPattern(pattern).
		SetServerUsers(h.pbUsers()).
		SetEndpoints(endpoints).
		SetStreamListenerFactory(retryListenerFactory{inner: h.listenFactory, log: h.log})
	if err := mux.Start(); err != nil {
		return fmt.Errorf("启动 mieru: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	h.mux = mux
	h.cancel = cancel
	h.started = true

	go h.acceptLoop(ctx, mux)
	h.log.Info("mieru 入站已就绪", "port", h.port, "用户数", h.users.Count())
	return nil
}

func (h *Inbound) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
	}
	if h.mux != nil {
		h.mux.Close()
		h.mux = nil
	}
	h.started = false
	return nil
}

func (h *Inbound) acceptLoop(ctx context.Context, mux *protocol.Mux) {
	for {
		conn, err := mux.Accept()
		if err != nil {
			// mux.Accept 只是读 mux 内部的会话通道，底层监听的 EMFILE 之类
			// 到不了这里（由 listener.go 在 mux 之下退避重试）；它只在 mux
			// 被关闭或启动失败时报错，两者都是终态，所以这里退出而不重试。
			// 用 ctx 区分「正常收摊」和「真出错」，否则每次停服都会刷一条误导性日志。
			select {
			case <-ctx.Done():
				return
			default:
			}
			h.log.Error("mieru Accept 失败", "err", err)
			return
		}
		go h.handle(ctx, conn)
	}
}

func (h *Inbound) handle(ctx context.Context, proxyConn net.Conn) {
	defer proxyConn.Close()

	userCtx, ok := proxyConn.(apicommon.UserContext)
	if !ok {
		h.log.Warn("mieru 连接没有用户上下文，已丢弃")
		return
	}

	// 顺序不能改：必须先读完 socks5 请求，再问 UserName()。
	//
	// mieru 的用户身份是在首个数据包解密成功时才确定的，
	// Accept 返回时连接上还一个字节都没读过 —— 此刻 UserName() 返回空串。
	// 上游示例看起来像是「拿到连接就有用户名」，那是因为它的 Accept
	// 内部已经替你读掉了 socks5 请求头。我们自己管 mux，这一步就得自己做，
	// 也就继承了这个顺序约束。
	//
	// 请求头必须限时读完，否则一条不说话的连接能一直占着 goroutine
	mcommon.SetReadTimeout(proxyConn, 10*time.Second)
	req := &model.Request{}
	err := req.ReadFromSocks5(proxyConn)
	mcommon.SetReadTimeout(proxyConn, 0)
	if err != nil {
		h.log.Debug("读取 socks5 请求失败", "err", err)
		h.reportConnError(proxyConn.RemoteAddr(), fmt.Errorf("mieru socks5 request: %w", err))
		return
	}

	// 用户名就是 UUID，也就是这条连接的口令：日志里只记内部 ID，不记它。
	name := userCtx.UserName()
	u, found := h.users.ByUUID(name)
	if found {
		// 先登记再复核：查到用户之后、登记之前被删的连接，复核时就会发现；
		// 登记之后才被删的，由 DelUsers 的 kick 关掉。
		defer h.track(name, proxyConn)()
		_, found = h.users.ByUUID(name)
	}
	if !found {
		// 用户刚被移除，而这条连接是更新之前建立的
		h.log.Warn("mieru 用户已失效")
		h.reportConnError(proxyConn.RemoteAddr(), ErrUserRevoked)
		return
	}

	// 设备数限制。mieru 自己管连接，不经 NativeCore 通用的入站会话，这一步得自己做 ——
	// 漏掉的话它就成了绕过限制的那个协议。
	if !h.online.Admit(u.ID, proxyConn.RemoteAddr(), u.DeviceLimit) {
		h.log.Info("拒绝连接：已达设备数上限", "user_id", u.ID, "limit", u.DeviceLimit)
		h.reportConnError(proxyConn.RemoteAddr(), ErrDeviceLimit)
		return
	}
	// 计费按负载，与其他协议同一口径（xiaobai 12-03 定）：上行只算真正写进上游的字节，下行只算送回客户端的
	// 负载；SOCKS5 应答、UDP 的封帧不算，被拦截、超限、拨不通的一律 0。所以不在整条隧道上计数：字节在路由判定
	// 之前就读进来了。TCP 见 handleTCP，UDP 见 runNativeUDPLoop。
	stats := h.stats.Get(u)
	// 限速仍套在整条隧道上：同一用户的所有连接、上下行共用一个令牌桶，UDP 走 packet-over-stream，一并限住。
	limited := core.NewSpeedLimitedConn(proxyConn, h.limiters.For(u))

	switch req.Command {
	case constant.Socks5ConnectCmd:
		h.handleTCP(ctx, limited, req, u, stats)
	case constant.Socks5UDPAssociateCmd:
		h.handleUDP(ctx, limited, u, stats)
	default:
		h.log.Warn("不支持的 socks5 命令", "cmd", req.Command)
		h.reportConnError(proxyConn.RemoteAddr(), fmt.Errorf("mieru socks5 command %d unsupported", req.Command))
	}
}

// handleTCP 与 handleUDP 拿认证过的用户：上游的路由元数据要带用户 ID（按用户的连接数上限、访问留证都按它算，
// 不带就是匿名流量）与入口链式编号。
func (h *Inbound) handleTCP(ctx context.Context, conn net.Conn, req *model.Request, user core.User, stats *counter.UserStats) {
	destination := M.ParseSocksaddr(req.DstAddr.String())
	h.mu.Lock()
	transport := h.transport
	h.mu.Unlock()
	if transport == nil {
		h.reportConnError(conn.RemoteAddr(), ErrNoTransport)
		return
	}
	sourceIP, sourcePort := sourceOf(conn)
	meta := route.Meta{Domain: destination.Fqdn, IP: destination.Addr, Port: destination.Port, Network: "tcp", Protocol: "mieru", SourceIP: sourceIP, SourcePort: sourcePort, UserID: user.ID, ChainCode: user.ChainCode}
	target, err := transport.DialTCP(ctx, meta, destination)
	if err != nil {
		h.log.Debug("连接目标失败", "dst", req.DstAddr.String(), "err", err)
		h.reportConnError(conn.RemoteAddr(), fmt.Errorf("mieru dial target: %w", err))
		return
	}
	defer target.Close()

	local := target.LocalAddr().(*net.TCPAddr)
	resp := &model.Response{
		Reply:    constant.Socks5ReplySuccess,
		BindAddr: model.AddrSpec{IP: local.IP, Port: local.Port},
	}
	if err := resp.WriteToSocks5(conn); err != nil {
		return
	}
	// 两边都按写出去的字节计：写进上游的算上行，写回客户端的算下行。嗅探包装认出要拦截时写返回 0 与错误，不计。
	_ = mcommon.BidiCopy(countedWrites{Conn: conn, add: stats.AddDown}, countedWrites{Conn: target, add: stats.AddUp})
}

// countedWrites 只按写出去的字节计一个方向。内嵌的是 net.Conn 接口，不提升底层的 ReadFrom，io.Copy 一定经过 Write。
type countedWrites struct {
	net.Conn
	add func(int64)
}

func (c countedWrites) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		c.add(int64(n))
	}
	return n, err
}

// sourceOf 是认证过的这条流的对端地址（客户端来源），TCP 与 UDP 的 meta 都按它填：
// 访问留证记来源、分流按来源 IP 的条件都要它。取不到时返回零值。
func sourceOf(conn net.Conn) (netip.Addr, uint16) {
	host, port, err := net.SplitHostPort(conn.RemoteAddr().String())
	if err != nil {
		return netip.Addr{}, 0
	}
	ip, _ := netip.ParseAddr(host)
	p, _ := strconv.ParseUint(port, 10, 16)
	return ip, uint16(p)
}

func (h *Inbound) handleUDP(ctx context.Context, conn net.Conn, user core.User, stats *counter.UserStats) {
	h.mu.Lock()
	transport := h.transport
	h.mu.Unlock()
	if transport == nil {
		h.reportConnError(conn.RemoteAddr(), ErrNoTransport)
		return
	}

	// UDP 经 packet-over-stream 承载，目标 socket 由 NativeCore DataPlane 创建，
	// 保留 mieru 线格式，每个 UDP 目标仍走同一套策略与计量边界。
	resp := &model.Response{
		Reply: constant.Socks5ReplySuccess,
		// UDP 承载在已认证的这条流上，客户端经这条流回包，不会去连这个绑定地址。
		BindAddr: model.AddrSpec{IP: net.IPv4zero, Port: 0},
	}
	if err := resp.WriteToSocks5(conn); err != nil {
		return
	}
	if err := h.runNativeUDPLoop(ctx, conn, transport, user, stats); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) {
		h.log.Debug("mieru 原生 UDP 会话结束", "err", err)
	}
}

type mieruUDPInbound struct {
	payload []byte
	dst     model.AddrSpec
	header  []byte
}

type mieruUDPOutbound struct {
	payload []byte
	addr    net.Addr
}

type mieruUDPRoute struct {
	conn   net.PacketConn
	cancel context.CancelFunc
}

// runNativeUDPLoop 刻意留在 mieru 适配器内，不调用上游只认 *net.UDPConn 的辅助函数；
// 那样会强制直连 socket，绕过 NativeCore 的路由选择与计量。
func (h *Inbound) runNativeUDPLoop(ctx context.Context, streamConn net.Conn, transport Transport, user core.User, stats *counter.UserStats) error {
	sourceIP, sourcePort := sourceOf(streamConn)
	tunnel := apicommon.NewPacketOverStreamTunnel(streamConn)
	inCh := make(chan mieruUDPInbound)
	outCh := make(chan mieruUDPOutbound, 16)
	errCh := make(chan error, 2)
	loopCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() {
		buf := make([]byte, 1<<16)
		for {
			n, err := tunnel.Read(buf)
			if err != nil {
				errCh <- err
				return
			}
			dst, payload, header, err := parseMieruUDPPacket(buf[:n])
			if err != nil {
				errCh <- err
				return
			}
			item := mieruUDPInbound{payload: append([]byte(nil), payload...), dst: dst, header: header}
			select {
			case inCh <- item:
			case <-loopCtx.Done():
				return
			}
		}
	}()

	var routes sync.Map // map[string]*mieruUDPRoute
	defer func() {
		routes.Range(func(_, value any) bool {
			r := value.(*mieruUDPRoute)
			r.cancel()
			_ = r.conn.Close()
			return true
		})
	}()
	for {
		select {
		case err := <-errCh:
			return err
		case item := <-inCh:
			destination, err := resolveMieruUDPAddr(loopCtx, item.dst)
			if err != nil {
				return err
			}
			key := destination.String()
			value, loaded := routes.Load(key)
			var r *mieruUDPRoute
			if loaded {
				r = value.(*mieruUDPRoute)
			} else {
				metaIP, _ := netip.ParseAddr(destination.IP.String())
				meta := route.Meta{Network: "udp", Protocol: "mieru", IP: metaIP, Port: uint16(destination.Port), SourceIP: sourceIP, SourcePort: sourcePort, UserID: user.ID, ChainCode: user.ChainCode}
				if item.dst.FQDN != "" {
					meta.Domain = item.dst.FQDN
				}
				pc, err := transport.ListenUDP(loopCtx, meta, M.ParseSocksaddrHostPort(destination.IP.String(), uint16(destination.Port)))
				if err != nil {
					// 只丢这一包、会话照旧：新目标被拒（连接数上限、拦截）不能连累同一会话里已开着的目标（已开的不踢）。
					h.log.Debug("mieru UDP 新目标建上游失败，丢这一包", "uid", user.ID, "err", err)
					continue
				}
				// 嗅探包装攒下、排队的包 WriteTo 时返回 0，真发出去时经它补记（同 kernel 的 billUplink）。
				if b, ok := pc.(interface{ SetUplinkBill(func(int64)) }); ok {
					b.SetUplinkBill(stats.AddUp)
				}
				routeCtx, routeCancel := context.WithCancel(loopCtx)
				r = &mieruUDPRoute{conn: pc, cancel: routeCancel}
				actual, already := routes.LoadOrStore(key, r)
				if already {
					routeCancel()
					_ = pc.Close()
					r = actual.(*mieruUDPRoute)
				} else {
					go h.readMieruUDPRoute(routeCtx, pc, outCh)
				}
			}
			n, err := r.conn.WriteTo(item.payload, destination)
			if n > 0 {
				stats.AddUp(int64(n))
			}
			if err != nil {
				// 已开的目标写不出去（如嗅探后才判成拦截）：只收掉这个目标、丢这一包，会话照旧；再发往它时重建。
				h.log.Debug("mieru UDP 目标写失败，收掉这个目标", "uid", user.ID, "err", err)
				if routes.CompareAndDelete(key, r) {
					r.cancel()
					_ = r.conn.Close()
				}
				continue
			}
		case item := <-outCh:
			if _, err := writeMieruUDPPacket(tunnel, item.addr, item.payload); err != nil {
				return err
			}
			stats.AddDown(int64(len(item.payload)))
		case <-loopCtx.Done():
			return loopCtx.Err()
		}
	}
}

func (h *Inbound) readMieruUDPRoute(ctx context.Context, conn net.PacketConn, outCh chan<- mieruUDPOutbound) {
	buf := make([]byte, 1<<16)
	for {
		n, addr, err := conn.ReadFrom(buf)
		if err != nil {
			return
		}
		item := mieruUDPOutbound{payload: append([]byte(nil), buf[:n]...), addr: addr}
		select {
		case outCh <- item:
		case <-ctx.Done():
			return
		}
	}
}

func parseMieruUDPPacket(pkt []byte) (model.AddrSpec, []byte, []byte, error) {
	if len(pkt) <= 6 || pkt[0] != 0 || pkt[1] != 0 || pkt[2] != 0 {
		return model.AddrSpec{}, nil, nil, fmt.Errorf("invalid mieru UDP associate packet")
	}
	r := bytes.NewReader(pkt[3:])
	dst := model.AddrSpec{}
	if err := dst.ReadFromSocks5(r); err != nil {
		return model.AddrSpec{}, nil, nil, err
	}
	headerLen := len(pkt) - r.Len()
	return dst, pkt[headerLen:], append([]byte(nil), pkt[:headerLen]...), nil
}

func resolveMieruUDPAddr(ctx context.Context, dst model.AddrSpec) (*net.UDPAddr, error) {
	if dst.IP != nil {
		return &net.UDPAddr{IP: dst.IP, Port: dst.Port}, nil
	}
	if dst.FQDN == "" {
		return nil, fmt.Errorf("mieru UDP destination has no address")
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "udp", dst.FQDN)
	if err != nil || len(addrs) == 0 {
		if err == nil {
			err = fmt.Errorf("no address for %s", dst.FQDN)
		}
		return nil, err
	}
	return &net.UDPAddr{IP: addrs[0].AsSlice(), Port: dst.Port}, nil
}

func writeMieruUDPPacket(tunnel *apicommon.PacketOverStreamTunnel, addr net.Addr, payload []byte) (int, error) {
	var spec model.NetAddrSpec
	if err := spec.From(addr); err != nil {
		return 0, err
	}
	var buf bytes.Buffer
	buf.Write([]byte{0, 0, 0})
	if err := spec.WriteToSocks5(&buf); err != nil {
		return 0, err
	}
	buf.Write(payload)
	return tunnel.Write(buf.Bytes())
}

// ShareLimiters 让本入站改用同一面板共用的限速桶（kernel.limiterSharer）。
func (i *Inbound) ShareLimiters(p *core.SpeedLimiters, nodeCapKbps int) {
	i.limiters.Share(p, nodeCapKbps)
}
