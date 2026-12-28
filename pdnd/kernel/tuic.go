package kernel

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"github.com/aegispanel/nodeagent/kernel/base"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	tuic "github.com/aegispanel/nodeagent/internal/nativewire/tuic"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	"github.com/gofrs/uuid/v5"
	"github.com/sagernet/sing/common/auth"
	"github.com/sagernet/sing/common/buf"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

type tuicSlot struct {
	user   core.User
	uuid   [16]byte
	active bool
}

type tuicAdapter struct {
	spec InboundSpec

	mu       sync.RWMutex
	users    map[string]int
	slots    []tuicSlot
	sessions userSessions
	// outer 是 QUIC 连接表，只在热升级后的上一代里用来关空着的连接（outer_idle.go）。
	outer  outerSessions
	online onlineDevices
	// udpQuota 限每用户在途 UDP 会话数（udp_session_quota.go）。
	udpQuota  udpSessionQuota
	service   *tuic.Service[int]
	packet    net.PacketConn
	plane     DataPlane
	connErr   connErrorReporter
	limiters  core.SpeedLimiters
	ctx       context.Context
	cancel    context.CancelFunc
	closed    bool
	active    map[net.Conn]struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
	updateMu  sync.Mutex
}

var _ Adapter = (*tuicAdapter)(nil)
var _ N.TCPConnectionHandlerEx = (*tuicAdapter)(nil)
var _ N.UDPConnectionHandlerEx = (*tuicAdapter)(nil)

func newTUICAdapter(spec InboundSpec) (Adapter, error) {
	return &tuicAdapter{
		spec: spec, users: make(map[string]int),
		active: make(map[net.Conn]struct{}),
	}, nil
}

func (a *tuicAdapter) Protocol() string { return "tuic" }

func (a *tuicAdapter) Validate(spec InboundSpec) error {
	if !strings.EqualFold(spec.Config.Protocol, "tuic") {
		return fmt.Errorf("tuic adapter received protocol %q", spec.Config.Protocol)
	}
	if spec.Config.Port < 1 || spec.Config.Port > 65535 {
		return fmt.Errorf("tuic port is invalid")
	}
	if network := strings.TrimSpace(base.RawString(spec.Config.Raw, "network")); network != "" && !strings.EqualFold(network, "udp") {
		return fmt.Errorf("tuic requires UDP transport, got %q", network)
	}
	if err := checkInboundCertificate(spec.Config.Raw); err != nil {
		return fmt.Errorf("tuic %w", err)
	}
	if cc := strings.ToLower(strings.TrimSpace(base.RawString(spec.Config.Raw, "congestion_control"))); cc != "" && cc != "cubic" && cc != "new_reno" && cc != "bbr" {
		return fmt.Errorf("tuic unsupported congestion_control %q", cc)
	}
	for _, key := range []string{"auth_timeout", "heartbeat", "udp_timeout"} {
		if value, exists := spec.Config.Raw[key]; exists {
			if _, err := parseHysteriaDuration(value); err != nil {
				return fmt.Errorf("tuic %s: %w", key, err)
			}
		}
	}
	if value, exists := spec.Config.Raw["zero_rtt"]; exists {
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("tuic zero_rtt must be boolean")
		}
	}
	// udp_over_stream 是客户端侧的选择：它决定客户端把 UDP 包走 QUIC
	// datagram 还是走一条流。服务端两种都收，没有对应的开关可以设。
	//
	// 这里明确拒绝而不是忽略。原先是「只校验类型、Start 里从不读取」，
	// 于是管理员在面板上勾了它、保存成功、然后什么都没发生——配了没用
	// 是最误导的一种状态，比配不了更糟。
	//
	// 这个问题是逐个协议对比「面板允许配的字段」和「适配器真正读取的
	// 字段」找出来的。同一轮核查里另外两个看着像的其实没问题：
	// shadowtls 的 version 和 shadowsocks 的 plugin 都是读出来就为了
	// 报错拒绝，属于有意为之。
	//
	// 试过把这个核查写成自动化测试，没成。它要区分的是「读了值用来校验
	// 类型」和「读了值用来拒绝功能」，这两者在源码里长得一模一样——都是
	// 取值、if、return fmt.Errorf。写出来的版本要么漏报（放过了这里的
	// 原始 bug），要么误报（把上面那两个正当的拒绝也算进去）。拿修复前
	// 的代码回放才发现它其实抓不住目标，删掉了：一个抓不住的测试比没有
	// 更糟，它会让人以为这一类问题有人盯着。
	//
	// 新增配置项时的人工检查点：字段加进面板 schema 之后，确认适配器的
	// Start 路径真的读它，而不是只在 Validate 里校验一下类型。
	if _, exists := spec.Config.Raw["udp_over_stream"]; exists {
		return fmt.Errorf("tuic 入站没有 udp_over_stream 开关：它是客户端侧的 UDP 中继模式选择，服务端两种都支持，请从配置里去掉")
	}
	return nil
}

func (a *tuicAdapter) Start(parent context.Context, spec InboundSpec, hooks AdapterHooks) error {
	if parent == nil || hooks.DataPlane == nil {
		return fmt.Errorf("tuic requires context and data plane")
	}
	if err := a.Validate(spec); err != nil {
		return err
	}
	getCert, err := inboundCertificate(spec.Config.Raw, hooks)
	if err != nil {
		return fmt.Errorf("tuic %w", err)
	}
	// QUIC 强制要求 ALPN：服务端不选，客户端直接
	// CRYPTO_ERROR 0x178 "server did not select an ALPN protocol"。
	// h3 是 TUIC 生态的事实默认，Mihomo 和 sing-box 的客户端在没配
	// alpn 时发的都是它。允许覆盖，但不能留空。
	//
	// 解析放在 WithCancel 之前：这里的出错分支会直接 return，夹在
	// context 创建之后就会漏掉 cancel。
	alpn, err := base.StringList(spec.Config.Raw["alpn"])
	if err != nil {
		return fmt.Errorf("tuic alpn: %w", err)
	}
	if len(alpn) == 0 {
		alpn = []string{"h3"}
	}
	ctx, cancel := context.WithCancel(parent)
	tlsConfig := &hysteria2TLSConfig{std: withSNILog(&tls.Config{
		GetCertificate: getCert,
		MinVersion:     tls.VersionTLS13,
		NextProtos:     alpn,
	}, spec.Config.Tag, a.Protocol())}
	congestionControl := strings.ToLower(strings.TrimSpace(base.RawString(spec.Config.Raw, "congestion_control")))
	zeroRTT, _ := spec.Config.Raw["zero_rtt"].(bool)
	authTimeout, heartbeat, udpTimeout := 3*time.Second, 10*time.Second, 5*time.Minute
	if value, exists := spec.Config.Raw["auth_timeout"]; exists {
		authTimeout, err = parseHysteriaDuration(value)
		if err != nil {
			cancel()
			return fmt.Errorf("tuic auth_timeout: %w", err)
		}
	}
	if value, exists := spec.Config.Raw["heartbeat"]; exists {
		heartbeat, err = parseHysteriaDuration(value)
		if err != nil {
			cancel()
			return fmt.Errorf("tuic heartbeat: %w", err)
		}
	}
	if value, exists := spec.Config.Raw["udp_timeout"]; exists {
		udpTimeout, err = parseHysteriaDuration(value)
		if err != nil {
			cancel()
			return fmt.Errorf("tuic udp_timeout: %w", err)
		}
	}
	connErr := newConnErrorReporter(hooks, spec, "tuic")
	service, err := tuic.NewService[int](tuic.ServiceOptions{
		Context: ctx, Logger: newSingConnErrorLogger(connErr, markTUICAuthError), TLSConfig: tlsConfig,
		CongestionControl: congestionControl, AuthTimeout: authTimeout,
		ZeroRTTHandshake: zeroRTT, Heartbeat: heartbeat, UDPTimeout: udpTimeout, Handler: a,
	})
	if err != nil {
		cancel()
		return fmt.Errorf("tuic service: %w", err)
	}
	listen := spec.Config.Listen
	if listen == "" {
		listen = "0.0.0.0"
	}
	packet, err := handoff.ListenPacket("udp", net.JoinHostPort(listen, strconv.Itoa(spec.Config.Port)))
	if err != nil {
		cancel()
		return err
	}
	a.mu.Lock()
	if a.closed || a.service != nil {
		a.mu.Unlock()
		cancel()
		_ = packet.Close()
		return fmt.Errorf("tuic adapter already started or closed")
	}
	a.spec, a.plane, a.ctx, a.cancel, a.service, a.packet = spec, hooks.DataPlane, ctx, cancel, service, packet
	a.connErr = connErr
	a.mu.Unlock()
	if err := a.syncUsers(); err != nil {
		_ = a.Close()
		return err
	}
	if err := service.Start(packet); err != nil {
		_ = a.Close()
		return fmt.Errorf("tuic listen: %w", err)
	}
	warnSmallQUICSocketBuffers("tuic", spec.Config.Port, packet)
	return nil
}

// markTUICAuthError 把 nativewire/tuic 认证流里的两种凭据错误归到 auth。
//
// 上游只给字符串错误（E.New），没有类型可认；两句文本出自仓库内的 fork
// （internal/nativewire/tuic/service.go 的 handleUniStream），改动时一并改这里。
func markTUICAuthError(err error) error {
	msg := err.Error()
	if strings.Contains(msg, "authentication: unknown user") || strings.Contains(msg, "authentication: token mismatch") {
		return base.MarkConnError(base.ConnErrAuth, err)
	}
	return err
}

func (a *tuicAdapter) syncUsers() error {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	a.mu.RLock()
	service := a.service
	indices := make([]int, 0, len(a.slots))
	uuidList := make([][16]byte, 0, len(a.slots))
	passwords := make([]string, 0, len(a.slots))
	for i, slot := range a.slots {
		if !slot.active {
			continue
		}
		indices = append(indices, i)
		uuidList = append(uuidList, slot.uuid)
		passwords = append(passwords, slot.user.UUID)
	}
	a.mu.RUnlock()
	if service != nil {
		service.UpdateUsers(indices, uuidList, passwords)
	}
	return nil
}

func (a *tuicAdapter) AddUsers(users []core.User) error {
	validated := make([]tuicSlot, 0, len(users))
	for _, user := range users {
		parsed, err := uuid.FromString(strings.TrimSpace(user.UUID))
		if err != nil {
			return fmt.Errorf("tuic user %q UUID is invalid", user.UUID)
		}
		user.UUID = parsed.String()
		validated = append(validated, tuicSlot{user: user, uuid: [16]byte(parsed), active: true})
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return fmt.Errorf("tuic adapter is closed")
	}
	parsedUsers := make([]tuicSlot, 0, len(validated))
	for _, slot := range validated {
		if _, exists := a.users[slot.user.UUID]; exists {
			continue
		}
		parsedUsers = append(parsedUsers, slot)
	}
	for _, slot := range parsedUsers {
		a.users[slot.user.UUID] = len(a.slots)
		a.slots = append(a.slots, slot)
	}
	a.mu.Unlock()
	return a.syncUsers()
}

func (a *tuicAdapter) UpsertUsers(users []core.User) error {
	validated := make([]tuicSlot, 0, len(users))
	for _, user := range users {
		parsed, err := uuid.FromString(strings.TrimSpace(user.UUID))
		if err != nil {
			return fmt.Errorf("tuic user %q UUID is invalid", user.UUID)
		}
		user.UUID = parsed.String()
		validated = append(validated, tuicSlot{user: user, uuid: [16]byte(parsed), active: true})
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return fmt.Errorf("tuic adapter is closed")
	}
	changed := false
	for _, slot := range validated {
		if index, exists := a.users[slot.user.UUID]; exists {
			a.slots[index].user = slot.user
			a.slots[index].uuid = slot.uuid
			a.slots[index].active = true
			changed = true
			continue
		}
		a.users[slot.user.UUID] = len(a.slots)
		a.slots = append(a.slots, slot)
		changed = true
	}
	a.mu.Unlock()
	if !changed {
		return nil
	}
	return a.syncUsers()
}

func (a *tuicAdapter) DelUsers(ids []string) error {
	a.mu.Lock()
	var removed []int64
	for _, id := range ids {
		parsed, err := uuid.FromString(strings.TrimSpace(id))
		if err != nil {
			continue
		}
		canonical := parsed.String()
		if index, ok := a.users[canonical]; ok {
			a.slots[index].active = false
			// 顺手丢掉这个用户的令牌桶，否则用户删了桶还留着。
			a.limiters.Remove(a.slots[index].user.ID)
			removed = append(removed, a.slots[index].user.ID)
			delete(a.users, canonical)
		}
	}
	a.mu.Unlock()
	err := a.syncUsers()
	// 先删表、再踢线（锁外关）：已有的 QUIC / AnyTLS 会话里属于他的流随之断开。
	a.sessions.revoke(removed)
	return err
}

func (a *tuicAdapter) SnapshotTraffic() ([]core.UserTraffic, error) {
	return a.sessions.snapshot(), nil
}

func (a *tuicAdapter) deviceTracker() *onlineDevices { return &a.online }

func (a *tuicAdapter) OnlineIPs() map[int64][]string { return a.online.snapshot() }

func (a *tuicAdapter) NewConnectionEx(ctx context.Context, conn net.Conn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_ = conn.Close()
		return
	}
	a.wg.Add(1)
	a.active[conn] = struct{}{}
	a.mu.Unlock()
	goGuarded(conn, func() {
		defer a.wg.Done()
		defer a.removeActive(conn)
		defer conn.Close()
		if onClose != nil {
			defer onClose(nil)
		}
		// 上一代排空时关空着的 QUIC 连接（outer_idle.go）；刚被关掉就不再接这条流。
		outer := outerRefFrom(ctx)
		if !a.outer.enter(outer) {
			return
		}
		defer a.outer.leave(outer, nil)
		epoch := a.sessions.epoch()
		index, user, ok := a.userFromContext(ctx)
		if admitErr := base.AdmissionError("tuic", ok, ok && a.online.enter(user, source.AddrString())); admitErr != nil {
			a.connErr.addr(StageSession, source.UDPAddr(), admitErr)
			return
		}
		defer a.online.leave(user, source.AddrString())
		sess := a.sessions.open(user, epoch, conn)
		if sess == nil {
			a.connErr.addr(StageSession, source.UDPAddr(), errSessionRevoked)
			return
		}
		defer sess.close()
		meta := route.Meta{Domain: destination.Fqdn, IP: destination.Addr, Port: destination.Port, Network: "tcp", Protocol: "tuic", SourceIP: source.Addr, SourcePort: source.Port, UserID: user.ID}
		upstream, err := a.plane.DialTCP(ctx, meta, destination)
		if err != nil {
			a.connErr.addr(StageSession, source.UDPAddr(), err)
			return
		}
		defer upstream.Close()
		// 子流的 Close 语义与 TCP 半关闭不同：沿用「一侧结束即两端全关」。
		sess.relay(conn, upstream, core.RelayOptions{Limiter: a.limiters.For(user), NoHalfClose: true})
		_ = index
	})
}

func (a *tuicAdapter) NewPacketConnectionEx(ctx context.Context, conn N.PacketConn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_ = conn.Close()
		return
	}
	a.wg.Add(1)
	a.mu.Unlock()
	goGuarded(conn, func() {
		defer a.wg.Done()
		defer conn.Close()
		if onClose != nil {
			defer onClose(nil)
		}
		// UDP 会话按最后收发包的时刻算空闲（outer_idle.go）。
		outer := outerRefFrom(ctx)
		if !a.outer.enterPacket(outer, conn) {
			return
		}
		defer a.outer.leave(outer, conn)
		// epoch 要在查用户之前取，见 userSessions 的竞态说明。
		epoch := a.sessions.epoch()
		_, user, ok := a.userFromContext(ctx)
		if admitErr := base.AdmissionError("tuic", ok, ok && a.online.enter(user, source.AddrString())); admitErr != nil {
			a.connErr.addr(StageSession, source.UDPAddr(), admitErr)
			return
		}
		defer a.online.leave(user, source.AddrString())
		if !a.udpQuota.acquire(user.ID) {
			a.connErr.addr(StageSession, source.UDPAddr(), udpSessionLimitError("tuic"))
			return
		}
		defer a.udpQuota.release(user.ID)
		// TUIC 只有首片带地址，后续分片的地址是空的；会话由先到的后续分片开出时（首片乱序或丢了），交来的目标为空。
		// 按空目标选出站，发往真实目标的包会被逐包复查（udpRouteGuard）丢掉，留证也记不到目标：先读出会话里第一个
		// 完整的包，按它的目标建会话，再把它放回读端最前面照常转发。
		if !destination.IsValid() {
			first := buf.NewPacket()
			dest, err := conn.ReadPacket(first)
			if err != nil || !dest.IsValid() {
				first.Release()
				if err == nil {
					a.connErr.addr(StageSession, source.UDPAddr(), errTUICNoDestination)
				}
				return
			}
			destination = dest
			conn = &tuicFirstPacketConn{PacketConn: conn, first: first, dest: dest}
		}
		meta := route.Meta{Domain: destination.Fqdn, IP: destination.Addr, Port: destination.Port, Network: "udp", Protocol: "tuic", SourceIP: source.Addr, SourcePort: source.Port, UserID: user.ID}
		guard := newUDPRouteGuard(ctx, a.plane, meta, destination)
		upstream, err := a.plane.ListenUDP(outbound.WithRouted(ctx, guard.firstRouted()), meta, destination)
		if err != nil {
			a.connErr.addr(StageSession, source.UDPAddr(), err)
			return
		}
		defer upstream.Close()
		// UDP 会话登记进用户连接表：删用户时关掉会话与上游 socket，不必等空闲超时。
		sess := a.sessions.open(user, epoch, conn, upstream)
		if sess == nil {
			a.connErr.addr(StageSession, source.UDPAddr(), errSessionRevoked)
			return
		}
		defer sess.close()
		// 与 Hysteria2 共用转发热路径（datagram_udp.go）：凑批上行、批量或逐包下行
		// 不复制负载、目标解析按会话缓存、流量原子累加到用户计数器。
		relayHy2UDP(ctx, conn, upstream, destination, guard, user.ID, a.limiters.For(user), sess.up(), sess.down())
	})
}

// errTUICNoDestination：会话里第一个完整的包也没有目标地址，客户端发错了，不建会话。
var errTUICNoDestination = errors.New("tuic UDP 会话的首包没有目标地址")

// tuicFirstPacketConn 把建会话前先读出的首包放回读端最前面（见 NewPacketConnectionEx 里目标为空的情形）。
// 只在上行 goroutine 里读，不加锁。
type tuicFirstPacketConn struct {
	N.PacketConn
	first *buf.Buffer
	dest  M.Socksaddr
}

func (c *tuicFirstPacketConn) ReadPacket(buffer *buf.Buffer) (M.Socksaddr, error) {
	if c.first == nil {
		return c.PacketConn.ReadPacket(buffer)
	}
	_, err := buffer.Write(c.first.Bytes())
	c.first.Release()
	c.first = nil
	return c.dest, err
}

func (a *tuicAdapter) userFromContext(ctx context.Context) (int, core.User, bool) {
	index, ok := auth.UserFromContext[int](ctx)
	if !ok {
		return 0, core.User{}, false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if index < 0 || index >= len(a.slots) || !a.slots[index].active {
		return 0, core.User{}, false
	}
	return index, a.slots[index].user, true
}

func (a *tuicAdapter) removeActive(conn net.Conn) {
	a.mu.Lock()
	delete(a.active, conn)
	a.mu.Unlock()
}

func (a *tuicAdapter) Close() error {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		cancel, service, packet := a.cancel, a.service, a.packet
		active := make([]net.Conn, 0, len(a.active))
		for conn := range a.active {
			active = append(active, conn)
		}
		a.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if service != nil {
			_ = service.Close()
		}
		if packet != nil {
			_ = packet.Close()
		}
		for _, conn := range active {
			_ = conn.Close()
		}
	})
	a.wg.Wait()
	return nil
}

func (a *tuicAdapter) usersBeforeStart() {}

func (a *tuicAdapter) userSessionTable() *userSessions { return &a.sessions }

func (a *tuicAdapter) outerSessionTable() *outerSessions { return &a.outer }

// ShareLimiters 让本入站与同一面板的其它入站共用按用户限速的令牌桶（limiterSharer）。
func (a *tuicAdapter) ShareLimiters(p *core.SpeedLimiters, nodeCapKbps int) {
	a.limiters.Share(p, nodeCapKbps)
}
