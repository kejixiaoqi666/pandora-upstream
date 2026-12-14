package kernel

import (
	"context"
	"fmt"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"github.com/aegispanel/nodeagent/kernel/base"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	nativeShadowTLS "github.com/aegispanel/nodeagent/internal/nativewire/shadowtls"
	"github.com/aegispanel/nodeagent/route"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
)

// shadowTLSAdapter owns the ShadowTLS v3 outer handshake and hands the
// authenticated inner stream to Pandora's native classic Shadowsocks decoder.
// The decoy connection is routed through DataPlane, so the adapter never opens
// an unaccounted compatibility socket itself.
type shadowTLSAdapter struct {
	spec     InboundSpec
	mu       sync.RWMutex
	inner    *shadowsocksAdapter
	service  *nativeShadowTLS.Service
	listener net.Listener
	plane    DataPlane
	connErr  connErrorReporter
	ctx      context.Context
	cancel   context.CancelFunc
	closed   bool
	active   map[net.Conn]struct{}
	wg       sync.WaitGroup
	// handshakeTimeout 交给 nativewire 服务，限定认证判定之前等对端的时间。
	// 生产恒为 inboundHandshakeTimeout，测试在 Start 之前改小。
	handshakeTimeout time.Duration
}

func newShadowTLSAdapter(spec InboundSpec) (Adapter, error) {
	method := shadowTLSMethod(spec.Config.Raw)
	innerValue, err := newShadowsocksAdapter(InboundSpec{Config: core.InboundConfig{Protocol: "shadowsocks", Raw: map[string]any{"method": method}}})
	if err != nil {
		return nil, err
	}
	return &shadowTLSAdapter{spec: spec, inner: innerValue.(*shadowsocksAdapter), active: make(map[net.Conn]struct{}), handshakeTimeout: inboundHandshakeTimeout}, nil
}

func (a *shadowTLSAdapter) Protocol() string { return "shadowtls" }

func (a *shadowTLSAdapter) Validate(spec InboundSpec) error {
	if !strings.EqualFold(spec.Config.Protocol, "shadowtls") {
		return fmt.Errorf("native shadowtls received protocol %q", spec.Config.Protocol)
	}
	if spec.Config.Port < 1 || spec.Config.Port > 65535 {
		return fmt.Errorf("shadowtls port is invalid")
	}
	if network, _ := spec.Config.Raw["network"].(string); network != "" && !strings.EqualFold(network, "tcp") {
		return fmt.Errorf("native shadowtls currently accepts tcp only")
	}
	version := shadowRawInt(spec.Config.Raw, "version", 3)
	if version != 3 {
		return fmt.Errorf("native shadowtls supports version 3 only")
	}
	if strings.TrimSpace(base.RawString(spec.Config.Raw, "password")) == "" {
		return fmt.Errorf("shadowtls outer password is required")
	}
	server := shadowTLSServer(spec.Config.Raw)
	if !server.IsValid() {
		return fmt.Errorf("shadowtls handshake server is required")
	}
	return nil
}

func (a *shadowTLSAdapter) Start(parent context.Context, spec InboundSpec, hooks AdapterHooks) error {
	if parent == nil || hooks.DataPlane == nil {
		return fmt.Errorf("shadowtls start requires context and data plane")
	}
	a.mu.Lock()
	if a.listener != nil || a.closed {
		a.mu.Unlock()
		return fmt.Errorf("shadowtls adapter already started or closed")
	}
	listen := spec.Config.Listen
	if listen == "" {
		listen = "0.0.0.0"
	}
	ln, err := handoff.Listen("tcp", net.JoinHostPort(listen, strconv.Itoa(spec.Config.Port)))
	if err != nil {
		a.mu.Unlock()
		return err
	}
	a.spec, a.plane = spec, hooks.DataPlane
	a.connErr = newConnErrorReporter(hooks, spec, "shadowtls")
	a.ctx, a.cancel = context.WithCancel(parent)
	a.inner.spec = InboundSpec{Config: core.InboundConfig{Protocol: "shadowsocks", Listen: listen, Port: spec.Config.Port, Raw: map[string]any{"method": shadowTLSMethod(spec.Config.Raw)}}}
	a.inner.plane = hooks.DataPlane
	// 内层 Shadowsocks 的会话失败记在外层 shadowtls 入站名下，运维按面板上的入站查。
	a.inner.connErr = a.connErr
	a.inner.ctx = a.ctx
	service, err := nativeShadowTLS.NewService(nativeShadowTLS.ServiceConfig{
		Version:     3,
		Users:       []nativeShadowTLS.User{{Name: "pandora", Password: base.RawString(spec.Config.Raw, "password")}},
		Handshake:   nativeShadowTLS.HandshakeConfig{Server: shadowTLSServer(spec.Config.Raw), Dialer: shadowTLSDialer{adapter: a}},
		StrictMode:  shadowRawBool(spec.Config.Raw, "strict", false),
		WildcardSNI: shadowTLSWildcardSNI(spec.Config.Raw),
		Handler:     shadowTLSHandler{adapter: a},
		Logger:      logger.NOP(),
		// 只限读 ClientHello 与和诱饵交换 ServerHello；超时错误带
		// os.ErrDeadlineExceeded，经下面的 tls-handshake 上报归 timeout 类。
		HandshakeTimeout: a.handshakeTimeout,
	})
	if err != nil {
		_ = ln.Close()
		a.cancel()
		a.mu.Unlock()
		return err
	}
	a.listener, a.service = ln, service
	a.mu.Unlock()
	a.wg.Add(1)
	go a.acceptLoop()
	return nil
}

func (a *shadowTLSAdapter) acceptLoop() {
	defer a.wg.Done()
	runAcceptLoop(a.ctx.Done(), a.listener.Accept, func(conn net.Conn) {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			_ = conn.Close()
			return
		}
		a.active[conn] = struct{}{}
		a.wg.Add(1)
		ctx := a.ctx
		service := a.service
		a.mu.Unlock()
		goGuarded(conn, func() {
			defer a.wg.Done()
			defer a.removeActive(conn)
			// NewConnection 的错误都出在外层伪装握手（读 ClientHello、与诱饵
			// 服务器中继、HMAC 校验），内层会话的失败由 inner.handleConn 自己报。
			if err := service.NewConnection(ctx, conn, M.SocksaddrFromNet(conn.RemoteAddr()), M.Socksaddr{}, nil); err != nil {
				a.connErr.conn(StageTLSHandshake, conn, err)
			}
			_ = conn.Close()
		})
	})
}

type shadowTLSHandler struct{ adapter *shadowTLSAdapter }

func (h shadowTLSHandler) NewConnectionEx(ctx context.Context, conn net.Conn, source, destination M.Socksaddr, _ N.CloseHandlerFunc) {
	_ = h.adapter.inner.handleConn(ctx, conn)
}

type shadowTLSDialer struct{ adapter *shadowTLSAdapter }

// DialContext 拨握手站点。站点来自面板配置，认证不过的连接都被转发过去，所以只连公网或本机回环
// （core.IsPublicOrLoopbackAddr，与回落同一口径）。经数据面拨号看不到最终的套接字：域名先在这里解析、
// 逐个核对，再按核对过的 IP 拨，免得核对与拨号各解析一次、中间换了地址。
func (d shadowTLSDialer) DialContext(ctx context.Context, network string, destination M.Socksaddr) (net.Conn, error) {
	if destination.String() == "" {
		return nil, fmt.Errorf("shadowtls decoy destination empty")
	}
	addrs := []netip.Addr{destination.Addr}
	if destination.Fqdn != "" {
		resolved, err := net.DefaultResolver.LookupNetIP(ctx, "ip", destination.Fqdn)
		if err != nil {
			return nil, err
		}
		addrs = resolved
	}
	err := core.ErrNonPublicTarget
	for _, ip := range addrs {
		if ip = ip.Unmap(); !core.IsPublicOrLoopbackAddr(ip) {
			continue
		}
		target := M.Socksaddr{Addr: ip, Port: destination.Port}
		meta := route.Meta{Domain: destination.Fqdn, IP: ip, Port: destination.Port, Network: "tcp", Protocol: "shadowtls-handshake"}
		var conn net.Conn
		if conn, err = d.adapter.plane.DialTCP(ctx, meta, target); err == nil {
			return conn, nil
		}
	}
	return nil, err
}
func (d shadowTLSDialer) ListenPacket(context.Context, M.Socksaddr) (net.PacketConn, error) {
	return nil, fmt.Errorf("shadowtls dialer does not support UDP")
}

// shadowTLSWildcardSNI 解析 wildcard_sni，默认关闭。
//
// 打开之后，服务端拿客户端给的 SNI 当握手目标，而不是配置里那个被借用
// 的站点——等于任何通过认证的用户都能让节点去连任意主机的 443，是一个
// SSRF 面。sing-box 那边这个开关同样默认关闭。
//
// 之前这里硬编码成 authed，除了上面那个问题，还让本地互操作测试连错了
// 地方：客户端 SNI 是 localhost，服务端就去连了本机 443 上真实跑着的
// 站点，握手回来的是那个站点的证书。
func shadowTLSWildcardSNI(raw map[string]any) nativeShadowTLS.WildcardSNI {
	switch strings.ToLower(strings.TrimSpace(base.RawString(raw, "wildcard_sni"))) {
	case "authed":
		return nativeShadowTLS.WildcardSNIAuthed
	case "all":
		return nativeShadowTLS.WildcardSNIAll
	default:
		return nativeShadowTLS.WildcardSNIOff
	}
}

func shadowTLSServer(raw map[string]any) M.Socksaddr {
	server := strings.TrimSpace(base.RawString(raw, "server"))
	if server == "" {
		server = strings.TrimSpace(base.RawString(raw, "handshake_server"))
	}
	if server == "" {
		return M.Socksaddr{}
	}
	// 握手目标没写端口时固定补 443。不读 server_port：配置文档摊平后它是本节点的入站监听端口，
	// 拿来连握手站点会连错端口（面板在下发前已把表单里的握手端口折进 server）。
	if !strings.Contains(server, ":") {
		server += ":443"
	}
	return M.ParseSocksaddr(server)
}
func shadowTLSMethod(raw map[string]any) string {
	method := strings.ToLower(strings.TrimSpace(base.RawString(raw, "method")))
	if method == "" {
		return "aes-256-gcm"
	}
	return method
}
func (a *shadowTLSAdapter) AddUsers(users []core.User) error    { return a.inner.AddUsers(users) }
func (a *shadowTLSAdapter) UpsertUsers(users []core.User) error { return a.inner.UpsertUsers(users) }
func (a *shadowTLSAdapter) DelUsers(ids []string) error         { return a.inner.DelUsers(ids) }
func (a *shadowTLSAdapter) SnapshotTraffic() ([]core.UserTraffic, error) {
	return a.inner.SnapshotTraffic()
}
func (a *shadowTLSAdapter) deviceTracker() *onlineDevices {
	if a.inner == nil {
		return nil
	}
	return a.inner.deviceTracker()
}
func (a *shadowTLSAdapter) OnlineIPs() map[int64][]string { return a.inner.OnlineIPs() }
func (a *shadowTLSAdapter) Close() error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return nil
	}
	a.closed = true
	if a.cancel != nil {
		a.cancel()
	}
	listener := a.listener
	active := make([]net.Conn, 0, len(a.active))
	for conn := range a.active {
		active = append(active, conn)
	}
	a.mu.Unlock()
	if listener != nil {
		_ = listener.Close()
	}
	for _, conn := range active {
		_ = conn.Close()
	}
	a.wg.Wait()
	// 内层 SS 从不 Start，但 sing-mux 子流进的是它的 wg（singMuxTrack 接的是 inner），
	// 外层连接都收尾之后再关它、等子流转发完。
	return a.inner.Close()
}

func (a *shadowTLSAdapter) removeActive(conn net.Conn) {
	a.mu.Lock()
	delete(a.active, conn)
	a.mu.Unlock()
}

func shadowRawInt(raw map[string]any, key string, fallback int) int {
	if value := base.RawValue(raw, key); value != nil {
		if parsed, valid := base.RawInt(value); valid {
			return parsed
		}
	}
	return fallback
}

func shadowRawBool(raw map[string]any, key string, fallback bool) bool {
	if value := base.RawValue(raw, key); value != nil {
		if parsed, valid := value.(bool); valid {
			return parsed
		}
	}
	return fallback
}

// innerAdapter 让关停排空与测试看到内层 Shadowsocks 的用户连接表。
func (a *shadowTLSAdapter) innerAdapter() Adapter { return a.inner }

func (a *shadowTLSAdapter) stopAccepting() { closeListener(&a.mu, &a.listener) }

func (a *shadowTLSAdapter) usersBeforeStart() {}

// ShareLimiters 委托内层 Shadowsocks（limiterSharer）。
func (a *shadowTLSAdapter) ShareLimiters(p *core.SpeedLimiters, nodeCapKbps int) {
	a.inner.limiters.Share(p, nodeCapKbps)
}
