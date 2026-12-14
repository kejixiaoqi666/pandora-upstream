package kernel

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"github.com/aegispanel/nodeagent/kernel/base"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
	quic "github.com/apernet/quic-go"
	"github.com/google/uuid"
	M "github.com/sagernet/sing/common/metadata"
)

const (
	juicityVersion      byte = 0
	juicityAuthenticate byte = 0
	juicityNetworkTCP   byte = 1
	juicityNetworkUDP   byte = 3
	juicityAuthBytes         = 2 + 16 + 32
	juicityMaxPacket         = 64 << 10
)

type juicityUser struct {
	user   core.User
	active bool
}

type juicityAdapter struct {
	spec InboundSpec

	mu       sync.RWMutex
	users    map[string]juicityUser
	sessions userSessions
	online   onlineDevices
	// udpQuota 限每用户在途 UDP 路由数（每个目标一个上游 socket，udp_session_quota.go）。
	udpQuota  udpSessionQuota
	plane     DataPlane
	connErr   connErrorReporter
	limiters  core.SpeedLimiters
	packet    net.PacketConn
	transport *quic.Transport
	listener  *quic.Listener
	ctx       context.Context
	cancel    context.CancelFunc
	closed    bool
	active    map[*quic.Conn]struct{}
	wg        sync.WaitGroup
}

var _ Adapter = (*juicityAdapter)(nil)

func newJuicityAdapter(spec InboundSpec) (Adapter, error) {
	return &juicityAdapter{
		spec:   spec,
		users:  make(map[string]juicityUser),
		active: make(map[*quic.Conn]struct{}),
	}, nil
}

func (a *juicityAdapter) Protocol() string { return "juicity" }

func (a *juicityAdapter) Validate(spec InboundSpec) error {
	if !strings.EqualFold(spec.Config.Protocol, "juicity") {
		return fmt.Errorf("juicity adapter received protocol %q", spec.Config.Protocol)
	}
	if spec.Config.Port < 1 || spec.Config.Port > 65535 {
		return fmt.Errorf("juicity port is invalid")
	}
	if network := strings.TrimSpace(base.RawString(spec.Config.Raw, "network")); network != "" && !strings.EqualFold(network, "udp") {
		return fmt.Errorf("juicity requires UDP transport, got %q", network)
	}
	if err := checkInboundCertificate(spec.Config.Raw); err != nil {
		return fmt.Errorf("juicity %w", err)
	}
	if cc := strings.ToLower(strings.TrimSpace(base.RawString(spec.Config.Raw, "congestion_control"))); cc != "" && cc != "cubic" && cc != "new_reno" && cc != "bbr" {
		return fmt.Errorf("juicity unsupported congestion_control %q", cc)
	}
	return nil
}

func (a *juicityAdapter) Start(parent context.Context, spec InboundSpec, hooks AdapterHooks) error {
	if parent == nil || hooks.DataPlane == nil {
		return fmt.Errorf("juicity requires context and data plane")
	}
	if err := a.Validate(spec); err != nil {
		return err
	}
	getCert, err := inboundCertificate(spec.Config.Raw, hooks)
	if err != nil {
		return fmt.Errorf("juicity %w", err)
	}
	listen := spec.Config.Listen
	if listen == "" {
		listen = "0.0.0.0"
	}
	packet, err := handoff.ListenPacket("udp", net.JoinHostPort(listen, strconv.Itoa(spec.Config.Port)))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	tlsConfig := &tls.Config{GetCertificate: getCert, MinVersion: tls.VersionTLS13, NextProtos: []string{"h3"}}
	transport := &quic.Transport{Conn: packet, ConnectionIDGenerator: handoff.QUICIDs(packet, quic.ConnectionIDFromBytes)}
	listener, err := transport.Listen(tlsConfig, &quic.Config{
		MaxIncomingStreams:    100,
		MaxIncomingUniStreams: 100,
		KeepAlivePeriod:       10 * time.Second,
		HandshakeIdleTimeout:  10 * time.Second,
		MaxIdleTimeout:        2 * time.Minute,
	})
	if err != nil {
		cancel()
		_ = packet.Close()
		return fmt.Errorf("juicity QUIC listener: %w", err)
	}
	a.mu.Lock()
	if a.closed || a.listener != nil {
		a.mu.Unlock()
		cancel()
		_ = listener.Close()
		_ = transport.Close()
		return fmt.Errorf("juicity adapter already started or closed")
	}
	a.spec, a.plane, a.packet, a.transport, a.listener, a.ctx, a.cancel = spec, hooks.DataPlane, packet, transport, listener, ctx, cancel
	a.connErr = newConnErrorReporter(hooks, spec, "juicity")
	a.wg.Add(1)
	a.mu.Unlock()
	go a.acceptLoop()
	warnSmallQUICSocketBuffers("juicity", spec.Config.Port, packet)
	return nil
}

func (a *juicityAdapter) acceptLoop() {
	defer a.wg.Done()
	for {
		a.mu.RLock()
		listener, ctx := a.listener, a.ctx
		a.mu.RUnlock()
		if listener == nil || ctx == nil {
			return
		}
		conn, err := listener.Accept(ctx)
		if err != nil {
			// 出错即退出是对的，不要改成退避重试：quic-go 的 Accept 只在 ctx
			// 结束或监听器关闭（Close 或底层 UDP socket 坏掉，closeErr 不会再
			// 变）时报错，之后每次调用都立刻返回同一个错误，重试只会空转。
			// 瞬时的 UDP 读错误由 quic-go 的 Transport 自己吞掉重读，到不了
			// 这里；TCP 类入站的退避在 accept_loop.go。
			return
		}
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			_ = conn.CloseWithError(0, "server closed")
			continue
		}
		a.active[conn] = struct{}{}
		a.wg.Add(1)
		a.mu.Unlock()
		goGuarded(nil, func() {
			defer a.wg.Done()
			defer a.removeActive(conn)
			a.handleConn(conn)
		})
	}
}

func (a *juicityAdapter) handleConn(conn *quic.Conn) {
	a.mu.RLock()
	ctx := a.ctx
	a.mu.RUnlock()
	if ctx == nil {
		_ = conn.CloseWithError(0, "server unavailable")
		return
	}
	authCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	uni, err := conn.AcceptUniStream(authCtx)
	cancel()
	if err != nil {
		a.connErr.addr(StageSession, conn.RemoteAddr(), fmt.Errorf("juicity authentication stream: %w", err))
		_ = conn.CloseWithError(0x100, "authentication stream required")
		return
	}
	epoch := a.sessions.epoch()
	user, err := a.authenticate(conn, uni)
	if err != nil {
		a.connErr.addr(StageSession, conn.RemoteAddr(), err)
		_ = conn.CloseWithError(0x101, "authentication failed")
		return
	}
	// The official client keeps this stream open for its optional underlay
	// authentication. Pandora's native stream/packet data plane does not use
	// that extension, but drains it so the peer can close cleanly.
	go func() { _, _ = io.Copy(io.Discard, uni) }()
	ip := remoteIP(conn.RemoteAddr())
	if !a.online.enter(user, ip) {
		a.connErr.addr(StageSession, conn.RemoteAddr(), base.DeviceLimitError("juicity"))
		_ = conn.CloseWithError(0x102, "device limit")
		return
	}
	defer a.online.leave(user, ip)
	// 整条 QUIC 连接属于一个用户：登记它，用户被移出名单时连同其上的流一起断。
	sess := a.sessions.open(user, epoch, closerFunc(func() error {
		return conn.CloseWithError(0x103, "user removed")
	}))
	if sess == nil {
		a.connErr.addr(StageSession, conn.RemoteAddr(), errSessionRevoked)
		_ = conn.CloseWithError(0x103, "user removed")
		return
	}
	defer sess.close()
	for {
		stream, err := conn.AcceptStream(ctx)
		if err != nil {
			return
		}
		a.mu.Lock()
		a.wg.Add(1)
		a.mu.Unlock()
		goGuarded(stream, func() {
			defer a.wg.Done()
			defer stream.Close()
			a.handleStream(ctx, conn, stream, user, ip)
		})
	}
}

func (a *juicityAdapter) authenticate(conn *quic.Conn, stream *quic.ReceiveStream) (core.User, error) {
	var auth [juicityAuthBytes]byte
	if _, err := io.ReadFull(stream, auth[:]); err != nil {
		return core.User{}, err
	}
	if auth[0] != juicityVersion || auth[1] != juicityAuthenticate {
		return core.User{}, fmt.Errorf("unsupported juicity authentication header")
	}
	id, err := uuid.FromBytes(auth[2:18])
	if err != nil {
		return core.User{}, err
	}
	a.mu.RLock()
	entry, ok := a.users[id.String()]
	a.mu.RUnlock()
	if !ok || !entry.active {
		return core.User{}, base.MarkAuthAttempt(fmt.Errorf("unknown juicity user"), auth[2:18])
	}
	state := conn.ConnectionState().TLS
	token, err := state.ExportKeyingMaterial(string(auth[2:18]), []byte(entry.user.UUID), 32)
	if err != nil {
		return core.User{}, err
	}
	if subtle.ConstantTimeCompare(token, auth[juicityAuthBytes-32:]) != 1 {
		return core.User{}, base.MarkAuthAttempt(fmt.Errorf("invalid juicity token"), auth[2:18])
	}
	return entry.user, nil
}

func (a *juicityAdapter) handleStream(ctx context.Context, conn *quic.Conn, stream *quic.Stream, user core.User, ip string) {
	var network [1]byte
	if _, err := io.ReadFull(stream, network[:]); err != nil {
		a.connErr.addr(StageSession, conn.RemoteAddr(), err)
		return
	}
	destination, err := readJuicityAddress(stream)
	if err != nil {
		a.connErr.addr(StageSession, conn.RemoteAddr(), err)
		return
	}
	switch network[0] {
	case juicityNetworkTCP:
		a.handleTCPStream(ctx, conn, stream, user, destination)
	case juicityNetworkUDP:
		a.handleUDPStream(ctx, conn, stream, user, ip, destination)
	default:
		a.connErr.addr(StageSession, conn.RemoteAddr(), fmt.Errorf("juicity network %d unsupported", network[0]))
	}
}

func (a *juicityAdapter) handleTCPStream(ctx context.Context, conn *quic.Conn, stream *quic.Stream, user core.User, destination juicityAddress) {
	sourceIP, sourcePort := sourceFromAddr(conn.RemoteAddr())
	meta := route.Meta{Domain: destination.domain(), IP: destination.ip(), Port: destination.Port, Network: "tcp", Protocol: "juicity", SourceIP: sourceIP, SourcePort: sourcePort, UserID: user.ID}
	upstream, err := a.plane.DialTCP(ctx, meta, M.ParseSocksaddrHostPort(destination.Host, destination.Port))
	if err != nil {
		a.connErr.addr(StageSession, conn.RemoteAddr(), err)
		return
	}
	defer upstream.Close()
	// QUIC 流的 Close 只关写方向，沿用「一侧结束即两端全关」。
	// 收尾时连读方向一起取消，否则另一方向会一直阻塞在读这条流上。
	client := &core.SplitStream{R: stream, W: stream, C: closerFunc(func() error {
		stream.CancelRead(0)
		return stream.Close()
	})}
	// 会话按整条 QUIC 连接登记，handleConn 不等流结束就注销：流在转发期间自己占住计数器，
	// 否则注销后的那次快照把计数器删掉，流最后搬的字节就丢了（同 sing-mux 子流）。
	counter := a.sessions.retain(user)
	if counter == nil {
		stream.CancelRead(0)
		return
	}
	defer a.sessions.release(counter)
	core.Relay(client, upstream, core.RelayOptions{Limiter: a.limiters.For(user), NoHalfClose: true, Up: counter.up, Down: counter.down})
}

func (a *juicityAdapter) AddUsers(users []core.User) error {
	validated := make([]juicityUser, 0, len(users))
	for _, user := range users {
		parsed, err := uuid.Parse(strings.TrimSpace(user.UUID))
		if err != nil {
			return fmt.Errorf("juicity user %q UUID is invalid", user.UUID)
		}
		user.UUID = parsed.String()
		validated = append(validated, juicityUser{user: user, active: true})
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return fmt.Errorf("juicity adapter is closed")
	}
	for _, entry := range validated {
		if _, exists := a.users[entry.user.UUID]; !exists {
			a.users[entry.user.UUID] = entry
		}
	}
	return nil
}

func (a *juicityAdapter) UpsertUsers(users []core.User) error {
	validated := make([]juicityUser, 0, len(users))
	for _, user := range users {
		parsed, err := uuid.Parse(strings.TrimSpace(user.UUID))
		if err != nil {
			return fmt.Errorf("juicity user %q UUID is invalid", user.UUID)
		}
		user.UUID = parsed.String()
		validated = append(validated, juicityUser{user: user, active: true})
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return fmt.Errorf("juicity adapter is closed")
	}
	for _, entry := range validated {
		if previous, exists := a.users[entry.user.UUID]; exists {
			a.limiters.Remove(previous.user.ID)
		}
		a.users[entry.user.UUID] = entry
	}
	return nil
}

func (a *juicityAdapter) DelUsers(ids []string) error {
	a.mu.Lock()
	var removed []int64
	for _, id := range ids {
		if parsed, err := uuid.Parse(strings.TrimSpace(id)); err == nil {
			key := parsed.String()
			// 顺手丢掉这个用户的令牌桶，否则用户删了桶还留着。
			if entry, ok := a.users[key]; ok {
				a.limiters.Remove(entry.user.ID)
				removed = append(removed, entry.user.ID)
			}
			delete(a.users, key)
		}
	}
	a.mu.Unlock()
	// 先删表、再踢线（锁外关）：已有的长连接、mux / QUIC 会话随之断开。
	a.sessions.revoke(removed)
	return nil
}

func (a *juicityAdapter) SnapshotTraffic() ([]core.UserTraffic, error) {
	return a.sessions.snapshot(), nil
}

func (a *juicityAdapter) deviceTracker() *onlineDevices { return &a.online }

func (a *juicityAdapter) OnlineIPs() map[int64][]string { return a.online.snapshot() }

func (a *juicityAdapter) addTraffic(user core.User, upload, download int64) {
	a.sessions.add(user, upload, download)
}

func (a *juicityAdapter) removeActive(conn *quic.Conn) {
	a.mu.Lock()
	delete(a.active, conn)
	a.mu.Unlock()
	_ = conn.CloseWithError(0, "connection complete")
}

func (a *juicityAdapter) Close() error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	if a.cancel != nil {
		a.cancel()
	}
	listener, transport, packet := a.listener, a.transport, a.packet
	active := make([]*quic.Conn, 0, len(a.active))
	for conn := range a.active {
		active = append(active, conn)
	}
	a.mu.Unlock()
	if listener != nil {
		_ = listener.Close()
	}
	if transport != nil {
		_ = transport.Close()
	}
	if packet != nil {
		_ = packet.Close()
	}
	for _, conn := range active {
		_ = conn.CloseWithError(0, "server closed")
	}
	a.wg.Wait()
	return nil
}

type juicityAddress struct {
	typ  byte
	Host string
	Port uint16
}

func (a juicityAddress) domain() string {
	if a.typ == 3 {
		return a.Host
	}
	return ""
}
func (a juicityAddress) ip() netip.Addr {
	parsed, _ := netip.ParseAddr(a.Host)
	return parsed
}
func readJuicityAddress(r io.Reader) (juicityAddress, error) {
	var typ [1]byte
	if _, err := io.ReadFull(r, typ[:]); err != nil {
		return juicityAddress{}, err
	}
	var out juicityAddress
	out.typ = typ[0]
	switch typ[0] {
	case 1:
		var raw [6]byte
		if _, err := io.ReadFull(r, raw[:]); err != nil {
			return out, err
		}
		out.Host = net.IP(raw[:4]).String()
		out.Port = binary.BigEndian.Uint16(raw[4:])
	case 4:
		var raw [18]byte
		if _, err := io.ReadFull(r, raw[:]); err != nil {
			return out, err
		}
		out.Host = net.IP(raw[:16]).String()
		out.Port = binary.BigEndian.Uint16(raw[16:])
	case 3:
		var length [1]byte
		if _, err := io.ReadFull(r, length[:]); err != nil {
			return out, err
		}
		if length[0] == 0 || length[0] > 253 {
			return out, fmt.Errorf("juicity domain length is invalid")
		}
		host := make([]byte, length[0])
		if _, err := io.ReadFull(r, host); err != nil {
			return out, err
		}
		var port [2]byte
		if _, err := io.ReadFull(r, port[:]); err != nil {
			return out, err
		}
		out.Host = string(host)
		out.Port = binary.BigEndian.Uint16(port[:])
	default:
		return out, fmt.Errorf("juicity address type %d is unsupported", typ[0])
	}
	if out.Port == 0 {
		return out, fmt.Errorf("juicity destination port is zero")
	}
	return out, nil
}

func marshalJuicityAddress(target juicityAddress) []byte {
	host := target.Host
	if ip := net.ParseIP(host); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			out := make([]byte, 7)
			out[0] = 1
			copy(out[1:5], v4)
			binary.BigEndian.PutUint16(out[5:], target.Port)
			return out
		}
		out := make([]byte, 19)
		out[0] = 4
		copy(out[1:17], ip.To16())
		binary.BigEndian.PutUint16(out[17:], target.Port)
		return out
	}
	if len(host) > 253 {
		host = host[:253]
	}
	out := make([]byte, 4+len(host))
	out[0] = 3
	out[1] = byte(len(host))
	copy(out[2:], host)
	binary.BigEndian.PutUint16(out[2+len(host):], target.Port)
	return out
}

func juicityAddressFromNetAddr(addr net.Addr) (juicityAddress, bool) {
	if addr == nil {
		return juicityAddress{}, false
	}
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		return juicityAddress{}, false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 {
		return juicityAddress{}, false
	}
	typ := byte(3)
	if parsed := net.ParseIP(host); parsed != nil {
		if parsed.To4() != nil {
			typ = 1
		} else {
			typ = 4
		}
	}
	return juicityAddress{typ: typ, Host: host, Port: uint16(n)}, true
}

func sourceFromAddr(addr net.Addr) (netip.Addr, uint16) {
	if addr == nil {
		return netip.Addr{}, 0
	}
	host, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		return netip.Addr{}, 0
	}
	ip, _ := netip.ParseAddr(host)
	n, _ := strconv.ParseUint(port, 10, 16)
	return ip, uint16(n)
}

func (a *juicityAdapter) usersBeforeStart() {}

func (a *juicityAdapter) userSessionTable() *userSessions { return &a.sessions }

// ShareLimiters 让本入站与同一面板的其它入站共用按用户限速的令牌桶（limiterSharer）。
func (a *juicityAdapter) ShareLimiters(p *core.SpeedLimiters, nodeCapKbps int) {
	a.limiters.Share(p, nodeCapKbps)
}
