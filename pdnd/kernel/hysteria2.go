package kernel

import (
	"context"
	"crypto/tls"
	"fmt"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"github.com/aegispanel/nodeagent/kernel/base"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/hy3wire"
	"github.com/aegispanel/nodeagent/internal/confnum"
	hy2 "github.com/aegispanel/nodeagent/internal/nativewire/hysteria2"
	"github.com/aegispanel/nodeagent/outbound"
	"github.com/aegispanel/nodeagent/route"
	"github.com/sagernet/sing-quic/hysteria"
	"github.com/sagernet/sing/common/auth"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"
	aTLS "github.com/sagernet/sing/common/tls"
)

func (c *hysteria2TLSConfig) ServerName() string     { return c.std.ServerName }
func (c *hysteria2TLSConfig) SetServerName(v string) { c.std.ServerName = v }
func (c *hysteria2TLSConfig) NextProtos() []string   { return append([]string(nil), c.std.NextProtos...) }
func (c *hysteria2TLSConfig) SetNextProtos(v []string) {
	c.std.NextProtos = append([]string(nil), v...)
}
func (c *hysteria2TLSConfig) STDConfig() (*tls.Config, error) {
	return c.std, nil
}
func (c *hysteria2TLSConfig) Client(conn net.Conn) (aTLS.Conn, error) {
	return &hysteria2TLSConn{Conn: tls.Client(conn, c.std)}, nil
}
func (c *hysteria2TLSConfig) Clone() aTLS.Config {
	return &hysteria2TLSConfig{std: c.std.Clone()}
}
func (c *hysteria2TLSConfig) Start() error { return nil }
func (c *hysteria2TLSConfig) Close() error { return nil }
func (c *hysteria2TLSConfig) Server(conn net.Conn) (aTLS.Conn, error) {
	return &hysteria2TLSConn{Conn: tls.Server(conn, c.std)}, nil
}

type hysteria2TLSConn struct{ *tls.Conn }

func (c *hysteria2TLSConn) NetConn() net.Conn { return c.Conn }

type hysteria2Slot struct {
	user   core.User
	active bool
}

type hysteria2Adapter struct {
	spec InboundSpec

	mu    sync.RWMutex
	users map[string]int
	slots []hysteria2Slot
	// sessions 登记 TCP 子流与 UDP 会话（删用户即断），流量也随搬随记在这里。
	sessions userSessions
	online   onlineDevices
	// udpQuota 限每用户在途 UDP 会话数（udp_session_quota.go）。
	udpQuota udpSessionQuota
	service  *hy2.Service[int]
	packet   net.PacketConn
	// tcpListener / tcpMux 是 HY3 tcp-fallback 的 TCP 入口（hysteria2_tcpfallback.go），没开为 nil。
	tcpListener net.Listener
	tcpMux      io.Closer
	plane       DataPlane
	connErr     connErrorReporter
	limiters    core.SpeedLimiters
	ctx         context.Context
	cancel      context.CancelFunc
	closed      bool
	active      map[net.Conn]struct{}
	closeOnce   sync.Once
	wg          sync.WaitGroup
	updateMu    sync.Mutex

	salamander string
	upBPS      uint64
	downBPS    uint64
	udpTimeout time.Duration
	// hy3 为真时以 hy3 名义注册（同一实现，见 docs/protocols/integration.md）。
	hy3 bool
}

var _ Adapter = (*hysteria2Adapter)(nil)
var _ N.TCPConnectionHandlerEx = (*hysteria2Adapter)(nil)
var _ N.UDPConnectionHandlerEx = (*hysteria2Adapter)(nil)

func newHysteria2Adapter(spec InboundSpec) (Adapter, error) {
	return &hysteria2Adapter{
		spec: spec, users: make(map[string]int),
		active: make(map[net.Conn]struct{}),
	}, nil
}

// newHY3Adapter 是 hy3 入站：与 hysteria2 共用实现，只换协议名，面板按 proto_hy3_v1 门禁投放。
func newHY3Adapter(spec InboundSpec) (Adapter, error) {
	adapter, _ := newHysteria2Adapter(spec)
	adapter.(*hysteria2Adapter).hy3 = true
	return adapter, nil
}

func (a *hysteria2Adapter) Protocol() string {
	if a.hy3 {
		return "hy3"
	}
	return "hysteria2"
}

func (a *hysteria2Adapter) Validate(spec InboundSpec) error {
	if !strings.EqualFold(spec.Config.Protocol, a.Protocol()) {
		return fmt.Errorf("%s adapter received protocol %q", a.Protocol(), spec.Config.Protocol)
	}
	if spec.Config.Port < 1 || spec.Config.Port > 65535 {
		return fmt.Errorf("hysteria2 port is invalid")
	}
	if network := strings.TrimSpace(base.RawString(spec.Config.Raw, "network")); network != "" && !strings.EqualFold(network, "udp") {
		return fmt.Errorf("hysteria2 requires UDP transport, got %q", network)
	}
	if err := checkInboundCertificate(spec.Config.Raw); err != nil {
		return fmt.Errorf("hysteria2 %w", err)
	}
	if _, _, err := hysteria2Obfs(spec.Config.Raw); err != nil {
		return err
	}
	for _, key := range []string{"up_mbps", "down_mbps"} {
		if value, exists := spec.Config.Raw[key]; exists {
			n, ok := nonNegativeInt(value)
			if !ok {
				return fmt.Errorf("hysteria2 %s must be a non-negative integer", key)
			}
			_ = n
		}
	}
	if _, err := hysteria2IgnoreClientBandwidth(spec.Config.Raw); err != nil {
		return err
	}
	if _, err := hysteria2ClientBandwidthCap(spec.Config.Raw); err != nil {
		return err
	}
	if _, err := hysteria2AdaptiveBrutal(spec.Config.Raw); err != nil {
		return err
	}
	caps, err := hysteria2ServerCaps(spec.Config.Raw)
	if err != nil {
		return err
	}
	if _, _, err := hysteria2PortPool(spec.Config.Raw, spec.Config.Port, caps); err != nil {
		return err
	}
	if _, err := hysteria2MASQUEMode(spec.Config.Raw); err != nil {
		return err
	}
	// obfs2 在混淆类型里开，能力位由服务端自动带上；只写在 hy3_caps 里等于谎报。
	if typ, _, _ := hysteria2Obfs(spec.Config.Raw); caps.Has(hy3wire.CapObfs2) && typ != hy2.ObfsTypeObfs2 {
		return fmt.Errorf("hysteria2 hy3_caps obfs2 requires obfs.type obfs2")
	}
	if value, exists := spec.Config.Raw["udp_timeout"]; exists {
		if _, err := parseHysteriaDuration(value); err != nil {
			return fmt.Errorf("hysteria2 udp_timeout: %w", err)
		}
	}
	if _, err := hysteria2UDPQueueSize(spec.Config.Raw); err != nil {
		return err
	}
	return nil
}

// hysteria2IgnoreClientBandwidth 读可选的 ignore_client_bandwidth（强制 BBR）：为真时服务端
// 无视客户端声明的带宽，连接一律走 BBR 并让客户端也用 BBR（AuthResponse 的 rx=auto），
// 不再按声明速率硬发（Brutal）。与 sing-box 同名同义，所以也同它一样不能与 up_mbps /
// down_mbps 同时给：那两个值只对 Brutal 有意义（封顶客户端声明的速率），BBR 下没有
// 「按节点封顶」这回事，带着它们只会让人以为限了速。每用户的限速（面板下发的
// speed_limit）与此无关，TCP 子流与 UDP 会话都照常套用户的令牌桶。
func hysteria2IgnoreClientBandwidth(raw map[string]any) (bool, error) {
	value, exists := raw["ignore_client_bandwidth"]
	if !exists || value == nil {
		return false, nil
	}
	ignore, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("hysteria2 ignore_client_bandwidth must be a boolean")
	}
	if ignore {
		for _, key := range []string{"up_mbps", "down_mbps"} {
			if n, _ := nonNegativeInt(raw[key]); n > 0 {
				return false, fmt.Errorf("hysteria2 ignore_client_bandwidth conflicts with %s", key)
			}
		}
	}
	return ignore, nil
}

// hysteria2UDPQueueSize 读可选的 udp_queue_size（每个 UDP 会话的接收队列长度，
// 16–65536，缺省 hy2.DefaultUDPQueueSize）。面板不下发它，只留给运维按机器调。
func hysteria2UDPQueueSize(raw map[string]any) (int, error) {
	value, exists := raw["udp_queue_size"]
	if !exists || value == nil {
		return hy2.DefaultUDPQueueSize, nil
	}
	n, ok := nonNegativeInt(value)
	if !ok || n < 16 || n > 65536 {
		return 0, fmt.Errorf("hysteria2 udp_queue_size must be an integer between 16 and 65536")
	}
	return n, nil
}

// hysteria2ClientBandwidthCap 读可选的 bandwidth_cap_mbps（Mbps）。
// 它是服务端对 Brutal 目标速率的上限，客户端声明只作提示，防虚报。
// 与 ignore_client_bandwidth 互斥：后者强制 BBR，没有 Brutal 速率可封。
func hysteria2ClientBandwidthCap(raw map[string]any) (uint64, error) {
	value, exists := raw["bandwidth_cap_mbps"]
	if !exists || value == nil {
		return 0, nil
	}
	n, ok := nonNegativeInt(value)
	if !ok || n > 1_000_000 {
		return 0, fmt.Errorf("hysteria2 bandwidth_cap_mbps must be a non-negative integer (Mbps)")
	}
	if n > 0 {
		ignore, err := hysteria2IgnoreClientBandwidth(raw)
		if err != nil {
			return 0, err
		}
		if ignore {
			return 0, fmt.Errorf("hysteria2 bandwidth_cap_mbps conflicts with ignore_client_bandwidth")
		}
	}
	return uint64(n) * hysteria.MbpsToBps, nil
}

// hysteria2AdaptiveBrutal 读可选的 adaptive_brutal（缺省关）。开启后按实测
// 丢包与吞吐闭环调整 Brutal 目标速率；BBR 下没有意义，与
// ignore_client_bandwidth 互斥。
func hysteria2AdaptiveBrutal(raw map[string]any) (bool, error) {
	value, exists := raw["adaptive_brutal"]
	if !exists || value == nil {
		return false, nil
	}
	on, ok := value.(bool)
	if !ok {
		return false, fmt.Errorf("hysteria2 adaptive_brutal must be a boolean")
	}
	if on {
		ignore, err := hysteria2IgnoreClientBandwidth(raw)
		if err != nil {
			return false, err
		}
		if ignore {
			return false, fmt.Errorf("hysteria2 adaptive_brutal conflicts with ignore_client_bandwidth")
		}
	}
	return on, nil
}

// hysteria2Obfs 读可选的 obfs：salamander（HY2 标准）或 obfs2（HY3，只有专属客户端
// 能连）。没配返回空类型。
func hysteria2Obfs(raw map[string]any) (typ, password string, err error) {
	value, ok := raw["obfs"]
	if !ok || value == nil {
		return "", "", nil
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return "", "", fmt.Errorf("hysteria2 obfs must be an object")
	}
	typ = strings.ToLower(strings.TrimSpace(base.RawString(obj, "type")))
	if typ != hy2.ObfsTypeSalamander && typ != hy2.ObfsTypeObfs2 {
		return "", "", fmt.Errorf("hysteria2 obfs type must be salamander or obfs2, got %q", typ)
	}
	password = strings.TrimSpace(base.RawString(obj, "password"))
	if password == "" {
		return "", "", fmt.Errorf("hysteria2 %s password is required", typ)
	}
	return typ, password, nil
}

// hysteria2PortPool 给 HY3 portpool 取候选端口（主端口加跳跃端口）与换端口间隔
// （hop_interval，缺省 30s）。声明了 portpool 却没配跳跃端口时报错：没有端口可分。
func hysteria2PortPool(raw map[string]any, mainPort int, caps hy3wire.Capability) ([]uint16, time.Duration, error) {
	if !caps.Has(hy3wire.CapPortPool) {
		return nil, 0, nil
	}
	hop, err := parseHysteria2HopPorts(base.RawString(raw, "hop_ports"), mainPort)
	if err != nil {
		return nil, 0, err
	}
	if len(hop) == 0 {
		return nil, 0, fmt.Errorf("hysteria2 hy3_caps portpool requires hop_ports")
	}
	pool := []uint16{uint16(mainPort)}
	for _, p := range hop {
		pool = append(pool, uint16(p))
	}
	interval := 30 * time.Second
	if s := strings.TrimSpace(base.RawString(raw, "hop_interval")); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d <= 0 {
			return nil, 0, fmt.Errorf("hysteria2 hop_interval: invalid duration %q", s)
		}
		interval = d
	}
	return pool, interval, nil
}

// hysteria2ServerCaps 读可选的 hy3_caps（逗号分隔的能力名）。空表示不协商，
// 认证响应不带 Hysteria-Caps 头，行为与 HY2 完全一致。未知能力名报错，
// 避免拼错后被静默忽略。
func hysteria2ServerCaps(raw map[string]any) (hy3wire.Capability, error) {
	value := strings.TrimSpace(base.RawString(raw, "hy3_caps"))
	if value == "" {
		return 0, nil
	}
	return hy3wire.ParseCapsStrict(value)
}

func (a *hysteria2Adapter) Start(parent context.Context, spec InboundSpec, hooks AdapterHooks) error {
	if parent == nil || hooks.DataPlane == nil {
		return fmt.Errorf("hysteria2 requires context and data plane")
	}
	if err := a.Validate(spec); err != nil {
		return err
	}
	getCert, err := inboundCertificate(spec.Config.Raw, hooks)
	if err != nil {
		return fmt.Errorf("hysteria2 %w", err)
	}
	stdTLS := withSNILog(&tls.Config{GetCertificate: getCert, MinVersion: tls.VersionTLS13}, spec.Config.Tag, a.Protocol())
	tlsConfig := &hysteria2TLSConfig{std: stdTLS}
	ctx, cancel := context.WithCancel(parent)
	connErr := newConnErrorReporter(hooks, spec, a.Protocol())

	var salamander, obfs2 string
	if typ, password, _ := hysteria2Obfs(spec.Config.Raw); typ == hy2.ObfsTypeObfs2 {
		obfs2 = password
	} else {
		salamander = password
	}
	up, _ := nonNegativeInt(spec.Config.Raw["up_mbps"])
	down, _ := nonNegativeInt(spec.Config.Raw["down_mbps"])
	// A zero timeout would make sing-quic's canceler expire the first packet
	// read immediately. Keep the panel default explicit and allow a raw value
	// to override it.
	udpTimeout := 5 * time.Minute
	if value, exists := spec.Config.Raw["udp_timeout"]; exists {
		udpTimeout, err = parseHysteriaDuration(value)
		if err != nil {
			cancel()
			return fmt.Errorf("hysteria2 udp_timeout: %w", err)
		}
	}
	udpQueueSize, err := hysteria2UDPQueueSize(spec.Config.Raw)
	if err != nil {
		cancel()
		return err
	}
	ignoreClientBandwidth, _ := hysteria2IgnoreClientBandwidth(spec.Config.Raw)
	capBPS, err := hysteria2ClientBandwidthCap(spec.Config.Raw)
	if err != nil {
		cancel()
		return err
	}
	adaptiveBrutal, _ := hysteria2AdaptiveBrutal(spec.Config.Raw)
	serverCaps, _ := hysteria2ServerCaps(spec.Config.Raw)
	portPool, portPoolInterval, err := hysteria2PortPool(spec.Config.Raw, spec.Config.Port, serverCaps)
	if err != nil {
		cancel()
		return err
	}
	masqueMode, _ := hysteria2MASQUEMode(spec.Config.Raw)
	service, err := hy2.NewService[int](hy2.ServiceOptions{
		PortPool: portPool, PortPoolInterval: portPoolInterval, MASQUEMode: masqueMode,
		Context: ctx, Logger: newSingConnErrorLogger(connErr, nil), SendBPS: uint64(up) * hysteria.MbpsToBps,
		ReceiveBPS: uint64(down) * hysteria.MbpsToBps, IgnoreClientBandwidth: ignoreClientBandwidth, SalamanderPassword: salamander,
		Obfs2Password: obfs2, ServerCaps: serverCaps, AdaptiveBrutal: adaptiveBrutal, BrutalCapBPS: capBPS,
		TLSConfig: tlsConfig, UDPTimeout: udpTimeout, UDPQueueSize: udpQueueSize, Handler: a,
		MasqueradeHandler: hysteria2RejectHandler(connErr),
	})
	if err != nil {
		cancel()
		return fmt.Errorf("hysteria2 service: %w", err)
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
	hopPortsStr := base.RawString(spec.Config.Raw, "hop_ports")
	hopPorts, hopErr := parseHysteria2HopPorts(hopPortsStr, spec.Config.Port)
	if hopErr != nil {
		cancel()
		_ = packet.Close()
		return hopErr
	}
	listenConn := packet
	if len(hopPorts) > 0 {
		var extraConns []net.PacketConn
		for _, port := range hopPorts {
			pConn, pErr := handoff.ListenPacket("udp", net.JoinHostPort(listen, strconv.Itoa(port)))
			if pErr != nil {
				for _, opened := range extraConns {
					_ = opened.Close()
				}
				_ = packet.Close()
				cancel()
				return &PortInUseError{Port: port, L4: "udp", Err: pErr}
			}
			extraConns = append(extraConns, pConn)
		}
		if len(extraConns) > 0 {
			listenConn = newHysteria2HopPacketConn(packet, extraConns)
		}
	}
	a.mu.Lock()
	if a.closed || a.service != nil {
		a.mu.Unlock()
		cancel()
		_ = listenConn.Close()
		return fmt.Errorf("hysteria2 adapter already started or closed")
	}
	a.spec, a.plane, a.ctx, a.cancel, a.service, a.packet = spec, hooks.DataPlane, ctx, cancel, service, listenConn
	a.connErr = connErr
	a.salamander, a.upBPS, a.downBPS, a.udpTimeout = salamander, uint64(up)*hysteria.MbpsToBps, uint64(down)*hysteria.MbpsToBps, udpTimeout
	a.mu.Unlock()
	if err := a.syncUsers(); err != nil {
		_ = a.Close()
		return err
	}
	if err := service.Start(listenConn); err != nil {
		_ = a.Close()
		return fmt.Errorf("hysteria2 listen: %w", err)
	}
	if hy3TCPFallback(spec.Config.Raw) {
		if err := a.startTCPFallback(ctx, listen, spec.Config.Port, stdTLS); err != nil {
			_ = a.Close()
			return err
		}
	}
	warnSmallQUICSocketBuffers(a.Protocol(), spec.Config.Port, packet)
	return nil
}

// hysteria2RejectHandler 替换 nativewire 缺省的 404 伪装处理器：响应照旧是
// 404（对探测者不暴露任何差别），只是先把这次拒绝上报出去。
//
// Hysteria2 的口令校验失败不报错、不打日志，直接交给伪装处理器——这是协议
// 抗探测的设计，代价是节点端对「密码不对」完全无感。伪装处理器因此是唯一
// 能看到它的地方。POST https://hysteria/auth 是认证请求（常量在 nativewire
// 的 internal 包里，引用不到，按协议线格式写死），其余都是探测。
func hysteria2RejectHandler(connErr connErrorReporter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.Host == "hysteria" && r.URL != nil && r.URL.Path == "/auth" {
			connErr.request(StageSession, r.RemoteAddr, base.MarkAuthAttempt(fmt.Errorf("hysteria2 auth rejected"), []byte(r.Header.Get("Hysteria-Auth"))))
		} else {
			connErr.request(StageSession, r.RemoteAddr, fmt.Errorf("hysteria2 non-auth HTTP/3 request"))
		}
		http.NotFound(w, r)
	})
}

// syncUsers 把整张槽位表同步进 nativewire 口令表，只在 Start 时用；之后的增减
// 走 PatchUsers 增量更新。停用的槽位不进口令表。
func (a *hysteria2Adapter) syncUsers() error {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	a.mu.RLock()
	service := a.service
	indices := make([]int, 0, len(a.users))
	passwords := make([]string, 0, len(a.users))
	for i, slot := range a.slots {
		if slot.active {
			indices = append(indices, i)
			passwords = append(passwords, slot.user.UUID)
		}
	}
	a.mu.RUnlock()
	if service != nil {
		service.UpdateUsers(indices, passwords)
	}
	return nil
}

func normalizeHysteria2Users(users []core.User) ([]core.User, error) {
	// Validate the entire batch before taking the state lock. A failed batch
	// must not partially publish users or leave the adapter locked.
	validated := make([]core.User, 0, len(users))
	for _, user := range users {
		password := strings.TrimSpace(user.UUID)
		if password == "" {
			return nil, fmt.Errorf("hysteria2 user password is empty")
		}
		user.UUID = password
		validated = append(validated, user)
	}
	return validated, nil
}

// putUsers 是 AddUsers / UpsertUsers 的共同实现。updateMu 在整个过程中持有
// （锁序 updateMu → mu，与 syncUsers 一致），保证口令表的增量与槽位表的变更
// 同序生效，并发的增删不会互相覆盖。
func (a *hysteria2Adapter) putUsers(users []core.User, upsert bool) error {
	validated, err := normalizeHysteria2Users(users)
	if err != nil {
		return err
	}
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return fmt.Errorf("hysteria2 adapter is closed")
	}
	var indices []int
	var passwords []string
	for _, user := range validated {
		password := user.UUID
		if index, exists := a.users[password]; exists {
			if upsert {
				// 口令不变、槽位不变，口令表无需改动。
				a.slots[index].user = user
				a.slots[index].active = true
			}
			continue
		}
		a.users[password] = len(a.slots)
		indices = append(indices, len(a.slots))
		passwords = append(passwords, password)
		a.slots = append(a.slots, hysteria2Slot{user: user, active: true})
	}
	service := a.service
	a.mu.Unlock()
	if service != nil && len(indices) > 0 {
		service.PatchUsers(nil, indices, passwords)
	}
	return nil
}

func (a *hysteria2Adapter) AddUsers(users []core.User) error {
	return a.putUsers(users, false)
}

func (a *hysteria2Adapter) UpsertUsers(users []core.User) error {
	return a.putUsers(users, true)
}

func (a *hysteria2Adapter) DelUsers(ids []string) error {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	a.mu.Lock()
	removed := make([]string, 0, len(ids))
	var removedIDs []int64
	for _, id := range ids {
		password := strings.TrimSpace(id)
		if index, ok := a.users[password]; ok {
			a.slots[index].active = false
			// 顺手丢掉这个用户的令牌桶，否则用户删了桶还留着。
			a.limiters.Remove(a.slots[index].user.ID)
			removedIDs = append(removedIDs, a.slots[index].user.ID)
			delete(a.users, password)
			removed = append(removed, password)
		}
	}
	service := a.service
	a.mu.Unlock()
	if service != nil && len(removed) > 0 {
		service.PatchUsers(removed, nil, nil)
	}
	// 先删表、再踢线（锁外关）：已有 QUIC 会话里属于他的 TCP 子流随之断开。
	a.sessions.revoke(removedIDs)
	return nil
}

func (a *hysteria2Adapter) SnapshotTraffic() ([]core.UserTraffic, error) {
	return a.sessions.snapshot(), nil
}

func (a *hysteria2Adapter) deviceTracker() *onlineDevices { return &a.online }

func (a *hysteria2Adapter) OnlineIPs() map[int64][]string { return a.online.snapshot() }

func (a *hysteria2Adapter) NewConnectionEx(ctx context.Context, conn net.Conn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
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
		epoch := a.sessions.epoch()
		index, user, ok := a.userFromContext(ctx)
		if admitErr := base.AdmissionError(a.Protocol(), ok, ok && a.online.enter(user, source.AddrString())); admitErr != nil {
			a.connErr.addr(StageSession, source.UDPAddr(), admitErr)
			if hs, ok := conn.(N.HandshakeFailure); ok {
				_ = hs.HandshakeFailure(fmt.Errorf("hysteria2 user is not authorized"))
			}
			return
		}
		defer a.online.leave(user, source.AddrString())
		sess := a.sessions.open(user, epoch, conn)
		if sess == nil {
			a.connErr.addr(StageSession, source.UDPAddr(), errSessionRevoked)
			return
		}
		defer sess.close()
		meta := route.Meta{Domain: destination.Fqdn, IP: destination.Addr, Port: destination.Port, Network: "tcp", Protocol: a.Protocol(), SourceIP: source.Addr, SourcePort: source.Port, UserID: user.ID}
		upstream, err := a.plane.DialTCP(ctx, meta, destination)
		if err != nil {
			a.connErr.addr(StageSession, source.UDPAddr(), err)
			if hs, ok := conn.(N.HandshakeFailure); ok {
				_ = hs.HandshakeFailure(err)
			}
			return
		}
		defer upstream.Close()
		if hs, ok := conn.(N.HandshakeSuccess); ok {
			if err := hs.HandshakeSuccess(); err != nil {
				return
			}
		}
		// QUIC 流通过 CloseWrite 发送 FIN，保留下行；空闲收尾由共用 Relay 限时。
		sess.relay(conn, upstream, core.RelayOptions{Limiter: a.limiters.For(user)})
		_ = index
	})
}

func (a *hysteria2Adapter) NewPacketConnectionEx(ctx context.Context, conn N.PacketConn, source M.Socksaddr, destination M.Socksaddr, onClose N.CloseHandlerFunc) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_ = conn.Close()
		return
	}
	a.wg.Add(1)
	a.mu.Unlock()
	go func() {
		defer a.wg.Done()
		defer conn.Close()
		if onClose != nil {
			defer onClose(nil)
		}
		// epoch 要在查用户之前取，见 userSessions 的竞态说明。
		epoch := a.sessions.epoch()
		_, user, ok := a.userFromContext(ctx)
		if admitErr := base.AdmissionError(a.Protocol(), ok, ok && a.online.enter(user, source.AddrString())); admitErr != nil {
			a.connErr.addr(StageSession, source.UDPAddr(), admitErr)
			return
		}
		defer a.online.leave(user, source.AddrString())
		if !a.udpQuota.acquire(user.ID) {
			a.connErr.addr(StageSession, source.UDPAddr(), udpSessionLimitError(a.Protocol()))
			return
		}
		defer a.udpQuota.release(user.ID)
		meta := route.Meta{Domain: destination.Fqdn, IP: destination.Addr, Port: destination.Port, Network: "udp", Protocol: a.Protocol(), SourceIP: source.Addr, SourcePort: source.Port, UserID: user.ID}
		guard := newUDPRouteGuard(ctx, a.plane, meta, destination)
		upstream, err := a.plane.ListenUDP(outbound.WithRouted(ctx, guard.firstRouted()), meta, destination)
		if err != nil {
			a.connErr.addr(StageSession, source.UDPAddr(), err)
			return
		}
		defer upstream.Close()
		// UDP 会话同样登记进用户连接表：删用户时关掉会话与上游 socket，两个方向
		// 的阻塞读立即返回，不必等空闲超时。
		sess := a.sessions.open(user, epoch, conn, upstream)
		if sess == nil {
			a.connErr.addr(StageSession, source.UDPAddr(), errSessionRevoked)
			return
		}
		defer sess.close()
		relayHy2UDP(ctx, conn, upstream, destination, guard, user.ID, a.limiters.For(user), sess.up(), sess.down())
	}()
}

func (a *hysteria2Adapter) userFromContext(ctx context.Context) (int, core.User, bool) {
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

func (a *hysteria2Adapter) removeActive(conn net.Conn) {
	a.mu.Lock()
	delete(a.active, conn)
	a.mu.Unlock()
}

func (a *hysteria2Adapter) Close() error {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		cancel, service, packet := a.cancel, a.service, a.packet
		tcpListener, tcpMux := a.tcpListener, a.tcpMux
		active := make([]net.Conn, 0, len(a.active))
		for conn := range a.active {
			active = append(active, conn)
		}
		a.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if tcpListener != nil {
			_ = tcpListener.Close()
			_ = tcpMux.Close()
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

// nonNegativeInt 读一个非负整数字段；缺省（nil）按 0。数值形态的归一见 confnum。
func nonNegativeInt(value any) (int, bool) {
	if value == nil {
		return 0, true
	}
	n, ok := confnum.Int(value)
	return n, ok && n >= 0
}

func (a *hysteria2Adapter) usersBeforeStart() {}

func (a *hysteria2Adapter) userSessionTable() *userSessions { return &a.sessions }

// ShareLimiters 让本入站与同一面板的其它入站共用按用户限速的令牌桶（limiterSharer）。
func (a *hysteria2Adapter) ShareLimiters(p *core.SpeedLimiters, nodeCapKbps int) {
	a.limiters.Share(p, nodeCapKbps)
}
