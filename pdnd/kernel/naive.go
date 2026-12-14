package kernel

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"github.com/aegispanel/nodeagent/kernel/base"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/route"
	M "github.com/sagernet/sing/common/metadata"
)

// naiveAdapter implements the NaiveProxy HTTP/2 CONNECT wire contract in
// Pandora. The first eight data writes/reads use Naive's 3-byte length/padding
// records; after that the stream is raw. No sing-box/xray data plane is used.
type naiveAdapter struct {
	spec     InboundSpec
	mu       sync.RWMutex
	users    map[string]proxyUser
	sessions userSessions
	online   onlineDevices
	listener net.Listener
	server   *http.Server
	plane    DataPlane
	connErr  connErrorReporter
	limiters core.SpeedLimiters
	ctx      context.Context
	cancel   context.CancelFunc
	closed   bool
	// fallback 接住非 CONNECT 请求与认证失败：配了 raw `fallback` 时反代到
	// 那里，否则是中性 404。
	fallback *probeFallback
	active   map[net.Conn]struct{}
	wg       sync.WaitGroup
}

func newNaiveAdapter(spec InboundSpec) (Adapter, error) {
	return &naiveAdapter{spec: spec, users: make(map[string]proxyUser), active: make(map[net.Conn]struct{})}, nil
}

func (a *naiveAdapter) Protocol() string { return "naive" }

func (a *naiveAdapter) Validate(spec InboundSpec) error {
	if !strings.EqualFold(spec.Config.Protocol, "naive") {
		return fmt.Errorf("native naive received protocol %q", spec.Config.Protocol)
	}
	if spec.Config.Port < 1 || spec.Config.Port > 65535 {
		return fmt.Errorf("naive port is invalid")
	}
	if network, _ := spec.Config.Raw["network"].(string); network != "" && !strings.EqualFold(network, "tcp") {
		return fmt.Errorf("native naive currently accepts tcp only")
	}
	security, _ := spec.Config.Raw["security"].(string)
	if security != "" && !strings.EqualFold(security, "none") {
		return fmt.Errorf("native naive rejects unsupported security %q", security)
	}
	enabled, ok := spec.Config.Raw["tls"].(bool)
	if !ok || !enabled {
		return fmt.Errorf("native naive requires TLS with ALPN h2")
	}
	if err := validateInboundTLSConfig(spec.Config.Raw); err != nil {
		return err
	}
	if _, err := parseProbeFallback(spec.Config.Raw); err != nil {
		return fmt.Errorf("naive %w", err)
	}
	return nil
}

func (a *naiveAdapter) Start(parent context.Context, spec InboundSpec, hooks AdapterHooks) error {
	if parent == nil || hooks.DataPlane == nil {
		return fmt.Errorf("native naive start requires context and data plane")
	}
	a.mu.Lock()
	if a.listener != nil || a.closed {
		a.mu.Unlock()
		return fmt.Errorf("native naive adapter already started or closed")
	}
	tlsConfig, _, err := loadInboundTLSConfig(spec.Config.Raw, hooks)
	if err != nil {
		a.mu.Unlock()
		return err
	}
	fallbackAddr, err := parseProbeFallback(spec.Config.Raw)
	if err != nil {
		a.mu.Unlock()
		return fmt.Errorf("naive %w", err)
	}
	tlsConfig = tlsConfig.Clone()
	// 与真 Web 服务器一样同时宣告 h2 与 http/1.1；只给 h2 时 http/1.1 客户端
	// 握完 TLS 就被关，是一眼可辨的特征。naive 客户端只用 h2。
	tlsConfig.NextProtos = []string{"h2", "http/1.1"}
	listen := spec.Config.Listen
	if listen == "" {
		listen = "0.0.0.0"
	}
	ln, err := handoff.Listen("tcp", net.JoinHostPort(listen, strconv.Itoa(spec.Config.Port)))
	if err != nil {
		a.mu.Unlock()
		return err
	}
	ln = tls.NewListener(ln, tlsConfig)
	a.spec, a.plane, a.connErr = spec, hooks.DataPlane, newConnErrorReporter(hooks, spec, "naive")
	a.fallback = newProbeFallback(fallbackAddr)
	a.ctx, a.cancel = context.WithCancel(parent)
	server := newInboundHTTPServer(http.HandlerFunc(a.serveHTTP), 64<<10)
	server.BaseContext = func(net.Listener) context.Context { return a.ctx }
	// TLS 在 tls.NewListener 里、由 net/http 握手：失败只出现在 ErrorLog，接到 connErr。
	server.ErrorLog = inboundHTTPErrorLog(a.connErr)
	server.Protocols = new(http.Protocols)
	server.Protocols.SetHTTP1(true)
	server.Protocols.SetHTTP2(true)
	a.listener, a.server = ln, server
	a.mu.Unlock()
	a.wg.Add(1)
	go func() { defer a.wg.Done(); _ = server.Serve(ln) }()
	return nil
}

func (a *naiveAdapter) serveHTTP(w http.ResponseWriter, req *http.Request) {
	if req == nil {
		return
	}
	if req.Method != http.MethodConnect || strings.TrimSpace(req.Header.Get("Padding")) == "" || len(req.Header.Get("Padding")) > 1024 {
		// 不是 naive 客户端的 CONNECT（探测、普通浏览器请求），按协议错误记，
		// 交给回落：对外就是一个普通网站。
		a.connErr.request(StageSession, req.RemoteAddr, fmt.Errorf("naive request is not a padded CONNECT"))
		a.fallback.ServeHTTP(w, req)
		return
	}
	epoch := a.sessions.epoch()
	name, password, ok := parseNaiveBasicAuth(req.Header.Get("Proxy-Authorization"))
	user, valid := a.lookupCredential(name, password)
	if !ok || !valid {
		// 认证失败也交给回落，不回 407：407 加 Proxy-Authenticate 就是在
		// 告诉探测方「这里是代理」（Caddy forwardproxy 的 probe_resistance
		// 同样把它当普通请求交给下一个 handler）。
		a.connErr.request(StageSession, req.RemoteAddr, base.MarkAuthAttempt(fmt.Errorf("naive credentials rejected"), []byte(name+":"+password)))
		a.fallback.ServeHTTP(w, req)
		return
	}
	destination, err := parseNaiveDestination(req)
	if err != nil {
		a.connErr.request(StageSession, req.RemoteAddr, err)
		naiveReject(w, http.StatusBadRequest)
		return
	}
	w.Header().Set("Padding", naivePaddingHeader())
	w.WriteHeader(http.StatusOK)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
	conn := newNaiveStreamConn(req.Body, w, req.RemoteAddr, w.(http.Flusher))
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_ = conn.Close()
		return
	}
	a.active[conn] = struct{}{}
	a.wg.Add(1)
	ctx := a.ctx
	a.mu.Unlock()
	defer a.wg.Done()
	defer a.removeActive(conn)
	if err := a.handleStream(ctx, conn, user, destination, epoch); err != nil {
		a.connErr.request(StageSession, req.RemoteAddr, err)
	}
}

func parseNaiveBasicAuth(value string) (string, string, bool) {
	parts := strings.Fields(value)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "basic") {
		return "", "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil {
		return "", "", false
	}
	credentials := strings.SplitN(string(decoded), ":", 2)
	if len(credentials) != 2 || credentials[0] == "" {
		return "", "", false
	}
	return credentials[0], credentials[1], true
}

func parseNaiveDestination(req *http.Request) (vlessDestination, error) {
	var out vlessDestination
	authority := strings.TrimSpace(req.Header.Get("-connect-authority"))
	if authority == "" && req.URL != nil {
		authority = strings.TrimSpace(req.URL.Host)
	}
	if authority == "" {
		authority = strings.TrimSpace(req.Host)
	}
	host, port, err := net.SplitHostPort(authority)
	if err != nil {
		return out, fmt.Errorf("naive CONNECT authority invalid: %w", err)
	}
	parsed, err := strconv.ParseUint(port, 10, 16)
	if err != nil || parsed == 0 {
		return out, fmt.Errorf("naive CONNECT port invalid")
	}
	if host == "" || strings.ContainsAny(host, "\r\n") {
		return out, fmt.Errorf("naive CONNECT host invalid")
	}
	out.Host, out.Port = host, uint16(parsed)
	if ip, err := netip.ParseAddr(host); err == nil {
		out.IP = ip
	} else {
		out.Domain = host
	}
	return out, nil
}

func (a *naiveAdapter) handleStream(ctx context.Context, conn net.Conn, user core.User, destination vlessDestination, epoch uint64) error {
	defer conn.Close()
	sess := a.sessions.open(user, epoch, conn)
	if sess == nil {
		return errSessionRevoked
	}
	defer sess.close()
	ip := remoteIP(conn.RemoteAddr())
	if !a.online.enter(user, ip) {
		return base.DeviceLimitError("naive")
	}
	defer a.online.leave(user, ip)
	sourceIP, _ := netip.ParseAddr(ip)
	meta := route.Meta{Domain: destination.Domain, IP: destination.IP, Port: destination.Port, Network: "tcp", Protocol: "naive", SourceIP: sourceIP, UserID: user.ID}
	upstream, err := a.plane.DialTCP(ctx, meta, M.ParseSocksaddrHostPort(destination.Host, destination.Port))
	if err != nil {
		return err
	}
	defer upstream.Close()
	sess.relay(conn, upstream, core.RelayOptions{Limiter: a.limiters.For(user)})
	return nil
}

func (a *naiveAdapter) lookupCredential(name, password string) (core.User, bool) {
	a.mu.RLock()
	entry, ok := a.users[name]
	a.mu.RUnlock()
	return entry.user, ok && entry.password == password
}
func (a *naiveAdapter) AddUsers(users []core.User) error {
	validated := make([]proxyUser, 0, len(users))
	for _, user := range users {
		name := strings.TrimSpace(user.UUID)
		if name == "" {
			return fmt.Errorf("naive user uuid is required")
		}
		user.UUID = name
		validated = append(validated, proxyUser{user: user, password: name})
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return fmt.Errorf("native naive adapter closed")
	}
	for _, entry := range validated {
		name := entry.password
		if _, exists := a.users[name]; !exists {
			a.users[name] = entry
		}
	}
	return nil
}
func (a *naiveAdapter) UpsertUsers(users []core.User) error {
	validated := make([]proxyUser, 0, len(users))
	for _, user := range users {
		name := strings.TrimSpace(user.UUID)
		if name == "" {
			return fmt.Errorf("naive user uuid is required")
		}
		user.UUID = name
		validated = append(validated, proxyUser{user: user, password: name})
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return fmt.Errorf("native naive adapter closed")
	}
	for _, entry := range validated {
		if previous, exists := a.users[entry.password]; exists {
			a.limiters.Remove(previous.user.ID)
		}
		a.users[entry.password] = entry
	}
	return nil
}

func (a *naiveAdapter) DelUsers(ids []string) error {
	a.mu.Lock()
	var removed []int64
	for _, id := range ids {
		name := strings.TrimSpace(id)
		// 顺手丢掉这个用户的令牌桶，否则用户删了桶还留着。
		if entry, ok := a.users[name]; ok {
			a.limiters.Remove(entry.user.ID)
			removed = append(removed, entry.user.ID)
		}
		delete(a.users, name)
	}
	a.mu.Unlock()
	// 先删表、再踢线（锁外关）：已有的长连接、mux / QUIC 会话随之断开。
	a.sessions.revoke(removed)
	return nil
}
func (a *naiveAdapter) SnapshotTraffic() ([]core.UserTraffic, error) {
	return a.sessions.snapshot(), nil
}
func (a *naiveAdapter) deviceTracker() *onlineDevices { return &a.online }
func (a *naiveAdapter) OnlineIPs() map[int64][]string { return a.online.snapshot() }
func (a *naiveAdapter) removeActive(conn net.Conn) {
	a.mu.Lock()
	delete(a.active, conn)
	a.mu.Unlock()
}
func (a *naiveAdapter) Close() error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	if a.cancel != nil {
		a.cancel()
	}
	listener, server := a.listener, a.server
	active := make([]net.Conn, 0, len(a.active))
	for conn := range a.active {
		active = append(active, conn)
	}
	a.mu.Unlock()
	if server != nil {
		_ = server.Close()
	} else if listener != nil {
		_ = listener.Close()
	}
	for _, conn := range active {
		_ = conn.Close()
	}
	a.wg.Wait()
	return nil
}

func naiveReject(w http.ResponseWriter, status int) {
	if hijacker, ok := w.(http.Hijacker); ok && status != http.StatusOK {
		if conn, _, err := hijacker.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	w.WriteHeader(status)
}

// naivePaddingHeader 生成响应头 Padding 的值，按 NaiveProxy 服务端
// （klzgrad/forwardproxy）的做法：长度在 [30, 62) 内随机，前 16 个字符取自
// 不会被 HPACK Huffman 压缩的 16 个符号（每个 4 比特随机选），其余补 '~'。
// 以前是固定串，长度与内容在 HPACK 之后都是常量，成了可被动识别的特征。
func naivePaddingHeader() string {
	var seed [9]byte
	_, _ = rand.Read(seed[:])
	length := naivePaddingMinLen + int(seed[8])%naivePaddingSpan
	bits := binary.BigEndian.Uint64(seed[:8])
	out := make([]byte, length)
	for i := 0; i < 16; i++ {
		out[i] = naivePaddingSymbols[bits&15]
		bits >>= 4
	}
	for i := 16; i < length; i++ {
		out[i] = '~'
	}
	return string(out)
}

const (
	naivePaddingMinLen  = 30
	naivePaddingSpan    = 32
	naivePaddingSymbols = "!#$()+<>?@[]^`{}"
)

type naiveStreamConn struct {
	reader  io.ReadCloser
	writer  http.ResponseWriter
	flusher http.Flusher
	remote  net.Addr
	state   naivePaddingState
	writeMu sync.Mutex
}
type naivePaddingState struct{ readFrames, writeFrames, readRemaining, paddingRemaining int }

func newNaiveStreamConn(reader io.ReadCloser, writer http.ResponseWriter, remote string, flusher http.Flusher) net.Conn {
	return &naiveStreamConn{reader: reader, writer: writer, flusher: flusher, remote: naiveAddr(remote)}
}
func (c *naiveStreamConn) Read(p []byte) (int, error) { return c.state.read(c.reader, p) }
func (c *naiveStreamConn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.state.write(c.writer, c.flusher, p)
}
func (c *naiveStreamConn) Close() error                     { return c.reader.Close() }
func (c *naiveStreamConn) LocalAddr() net.Addr              { return naiveAddr("pandora-naive") }
func (c *naiveStreamConn) RemoteAddr() net.Addr             { return c.remote }
func (c *naiveStreamConn) SetDeadline(time.Time) error      { return nil }
func (c *naiveStreamConn) SetReadDeadline(time.Time) error  { return nil }
func (c *naiveStreamConn) SetWriteDeadline(time.Time) error { return nil }
func (s *naivePaddingState) read(reader io.Reader, p []byte) (int, error) {
	if s.readRemaining > 0 {
		if len(p) > s.readRemaining {
			p = p[:s.readRemaining]
		}
		n, err := reader.Read(p)
		if err == nil {
			s.readRemaining -= n
		}
		return n, err
	}
	if s.paddingRemaining > 0 {
		if _, err := io.CopyN(io.Discard, reader, int64(s.paddingRemaining)); err != nil {
			return 0, err
		}
		s.paddingRemaining = 0
	}
	if s.readFrames < 8 {
		var header [3]byte
		if _, err := io.ReadFull(reader, header[:]); err != nil {
			return 0, err
		}
		size, pad := int(binary.BigEndian.Uint16(header[:2])), int(header[2])
		if size == 0 || size > 65535 {
			return 0, fmt.Errorf("naive data frame length invalid")
		}
		if len(p) > size {
			p = p[:size]
		}
		n, err := io.ReadFull(reader, p)
		if err == io.ErrUnexpectedEOF && n > 0 {
			err = nil
		}
		if err != nil {
			return n, err
		}
		s.readFrames++
		s.readRemaining = size - n
		s.paddingRemaining = pad
		return n, nil
	}
	return reader.Read(p)
}
func (s *naivePaddingState) write(writer io.Writer, flusher http.Flusher, p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	total := 0
	for len(p) > 0 {
		chunk := p
		if len(chunk) > 65535 {
			chunk = chunk[:65535]
		}
		if s.writeFrames < 8 {
			var padByte [1]byte
			_, _ = rand.Read(padByte[:])
			pad := int(padByte[0])
			packet := make([]byte, 3+len(chunk)+pad)
			binary.BigEndian.PutUint16(packet[:2], uint16(len(chunk)))
			packet[2] = byte(pad)
			copy(packet[3:], chunk)
			if pad > 0 {
				_, _ = rand.Read(packet[3+len(chunk):])
			}
			if _, err := writer.Write(packet); err != nil {
				return total, err
			}
			s.writeFrames++
		} else {
			if _, err := writer.Write(chunk); err != nil {
				return total, err
			}
		}
		total += len(chunk)
		p = p[len(chunk):]
		if flusher != nil {
			flusher.Flush()
		}
	}
	return total, nil
}

type naiveAddr string

func (a naiveAddr) Network() string { return "tcp" }
func (a naiveAddr) String() string  { return string(a) }

func (a *naiveAdapter) stopAccepting() { closeListener(&a.mu, &a.listener) }

func (a *naiveAdapter) usersBeforeStart() {}

func (a *naiveAdapter) userSessionTable() *userSessions { return &a.sessions }

// ShareLimiters 让本入站与同一面板的其它入站共用按用户限速的令牌桶（limiterSharer）。
func (a *naiveAdapter) ShareLimiters(p *core.SpeedLimiters, nodeCapKbps int) {
	a.limiters.Share(p, nodeCapKbps)
}
