package kernel

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/flesswire"
	anytls "github.com/aegispanel/nodeagent/internal/nativewire/anytls"
	"github.com/aegispanel/nodeagent/internal/nativewire/anytls/padding"
	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/sagernet/sing/common/logger"
	M "github.com/sagernet/sing/common/metadata"
)

// Fless 入站。2026-11-15 起在默认入站注册表（adapter_registry.go）与能力矩阵（nodeapi/protocols）里；
// 面板按 proto_fless_v1 能力决定投不投放。
type flessAdapter struct {
	mu            sync.RWMutex
	updateMu      sync.Mutex
	usersMu       sync.Mutex
	spec          InboundSpec
	ctx           context.Context
	cancel        context.CancelFunc
	listeners     []flessListener
	service       *anytls.Service
	plane         DataPlane
	asymmetric    *flesswire.AsymmetricServer
	entryRelay    *flesswire.EntryRelay
	ownerRelay    *flesswire.OwnerRelay
	relayListener net.Listener
	users         map[string]core.User
	active        map[net.Conn]struct{}
	closed        bool
	wg            sync.WaitGroup
	closeOnce     sync.Once
	sessions      userSessions
	online        onlineDevices
	udpQuota      udpSessionQuota
	limiters      core.SpeedLimiters
	connErr       connErrorReporter

	// relayDial 是内部链入口拨 owner 用的；只连公网、不连本机（core.DialPublic）。测试里的 owner 在回环上，换成普通拨号。
	relayDial func(ctx context.Context, network, address string) (net.Conn, error)
	// preauth 是认证完成之前的连接名额（全局与同源各有上限，满了踢最老的）；认证完成即归还。
	// active 只用来在 Close 时关连接，不设上限：认证过的连接由用户会话表与设备数管。
	preauth *sourceSlots
	// ownerPreauth 是内部链 owner 端口 mTLS 握完之前的名额（按对端地址），ownerPending 是握完、读到转交头
	// 之后到准入之前的名额（按转交头里的原始来源）；口径同 preauth，三份互不占用。
	ownerPreauth *sourceSlots
	ownerPending *sourceSlots
}

// 认证完成前的名额：一个入站 1024 条，同一来源（IPv4 地址、IPv6 /64）64 条。
// 同源留到每用户会话上限（16）的 4 倍：一个客户端一下开满会话、每条还有上行与迁移，NAT 后面还有别人，
// 同源 16 没有余量；这个数暂时没有实测数据支撑。全局是同源的 16 倍：占满全局至少要 16 个来源。
// 不按 /24、/48 再聚合一级：会连累同一 CGNAT 段里的正常用户。
// 实测每条认证前连接（过了 REALITY、没发数据）在服务端约 27KB（堆加协程栈），占满约 28MB。
//
// 内部链 owner 端口 mTLS 握完之前（ownerPreauth）同源放到 256、全局仍 1024：节点重启或网络抖动后，
// 同一个入口上的大批客户端会同时重连，经入口转来的连接对 owner 来说都是入口这一个地址，同源 64 会让它们
// 在握 mTLS 时互相踢掉。这个阶段还没有凭据，同源放宽不给不带凭据的人新的口子：全局 1024 不变，
// 不带凭据的一方照样只能占满 1024（踢最老的），4 个来源就能占满，与放宽前 16 个来源相比更容易，
// 但占满的后果相同（入口新握的连接踢掉最老的，照样握得进来）。
const (
	flessPreauthMax            = 1024
	flessPreauthPerSource      = 64
	flessOwnerPreauthPerSource = 256
)

var _ Adapter = (*flessAdapter)(nil)

func newFlessAdapter(spec InboundSpec) (Adapter, error) {
	return &flessAdapter{spec: spec, users: make(map[string]core.User), active: make(map[net.Conn]struct{}),
		relayDial: func(ctx context.Context, network, address string) (net.Conn, error) {
			return core.DialPublic(ctx, net.Dialer{}, network, address)
		},
		preauth:      newSourceSlots(fixedSlotLimits(flessPreauthMax, flessPreauthPerSource), nil),
		ownerPreauth: newSourceSlots(fixedSlotLimits(flessPreauthMax, flessOwnerPreauthPerSource), nil),
		ownerPending: newSourceSlots(fixedSlotLimits(flessPreauthMax, flessPreauthPerSource), nil)}, nil
}

func (a *flessAdapter) Protocol() string { return "fless" }

func (a *flessAdapter) Validate(spec InboundSpec) error {
	if spec.Config.Protocol != "fless" || spec.Config.Port != 443 {
		return errors.New("fless 需要 protocol=fless 与端口 443")
	}
	allowed := map[string]bool{"security": true, "network": true, "carrier": true, "wire_version": true,
		"dest": true, "server_names": true, "private_key": true, "short_ids": true, "max_time_diff": true, "xver": true,
		"topology": true, "scope": true, "additional_listeners": true, "relay": true}
	for key := range spec.Config.Raw {
		if !allowed[key] && !base.IsConfigEnvelopeKey(key) {
			return errors.New("fless 配置含未支持字段")
		}
	}
	for _, key := range []string{"security", "network", "carrier", "dest", "private_key"} {
		if value, exists := spec.Config.Raw[key]; exists {
			if _, ok := value.(string); !ok {
				return errors.New("fless 配置字段类型不合法")
			}
		}
	}
	version, validVersion := base.RawInt(spec.Config.Raw["wire_version"])
	if base.RawString(spec.Config.Raw, "security") != "reality" || !validVersion || version != 1 {
		return errors.New("fless 需要 security=reality 与 wire_version=1")
	}
	if network := base.RawString(spec.Config.Raw, "network"); network != "" && network != "tcp" {
		return errors.New("fless 外层仅支持 TCP")
	}
	carrier := base.RawString(spec.Config.Raw, "carrier")
	if carrier != "" && carrier != "direct" && carrier != "ftps" && carrier != "webdav" {
		return errors.New("fless 承载不支持")
	}
	if _, _, err := flessTopology(spec.Config.Raw); err != nil {
		return err
	}
	if _, err := ParseRealityServerConfig(spec.Config.Raw); err != nil {
		return err
	}
	if _, err := flessAdditionalSpecs(spec); err != nil {
		return err
	}
	_, err := parseFlessRelay(spec)
	return err
}

func (a *flessAdapter) Start(ctx context.Context, spec InboundSpec, hooks AdapterHooks) error {
	if err := a.Validate(spec); err != nil {
		return err
	}
	if ctx == nil || hooks.DataPlane == nil {
		return errors.New("fless 缺少上下文或数据面")
	}
	listeners, err := openFlessListeners(spec, func(endpoint InboundSpec) (net.Listener, error) {
		cfg, err := ParseRealityServerConfig(endpoint.Config.Raw)
		if err != nil {
			return nil, err
		}
		host := endpoint.Config.Listen
		if host == "" {
			host = "0.0.0.0"
		}
		return ListenReality("tcp", net.JoinHostPort(host, strconv.Itoa(endpoint.Config.Port)), cfg, realityDestDial(hooks))
	})
	if err != nil {
		return err
	}
	return a.startListeners(ctx, spec, hooks, listeners)
}

func (a *flessAdapter) startListeners(parent context.Context, spec InboundSpec, hooks AdapterHooks, listeners []flessListener) error {
	if err := a.Validate(spec); err != nil {
		closeFlessListeners(listeners)
		return err
	}
	if parent == nil || hooks.DataPlane == nil {
		closeFlessListeners(listeners)
		return errors.New("fless 缺少上下文或数据面")
	}
	extra, err := flessAdditionalSpecs(spec)
	if err != nil || len(listeners) != 1+len(extra) {
		closeFlessListeners(listeners)
		return errors.New("fless 入口装配与配置不一致")
	}
	for _, endpoint := range listeners {
		if endpoint.listener == nil || (endpoint.carrier != "direct" && endpoint.carrier != "ftps" && endpoint.carrier != "webdav") {
			closeFlessListeners(listeners)
			return errors.New("fless 入口装配无效")
		}
	}
	ctx, cancel := context.WithCancel(parent)
	service, err := anytls.NewService(anytls.ServiceConfig{PaddingScheme: padding.DefaultPaddingScheme, Handler: a, Logger: logger.NOP(), MaxIncomingStreams: 256, StreamHeaderTimeout: 10 * time.Second})
	if err != nil {
		cancel()
		closeFlessListeners(listeners)
		return err
	}
	a.mu.Lock()
	if a.closed || len(a.listeners) != 0 {
		a.mu.Unlock()
		cancel()
		closeFlessListeners(listeners)
		return errors.New("fless 已启动或关闭")
	}
	a.spec, a.ctx, a.cancel, a.service, a.plane = spec, ctx, cancel, service, hooks.DataPlane
	a.listeners = append([]flessListener(nil), listeners...)
	a.connErr = newConnErrorReporter(hooks, spec, "fless")
	for _, endpoint := range listeners {
		if realityListener, ok := endpoint.listener.(*RealityListener); ok {
			realityListener.SetHandshakeErrorHandler(a.connErr.realityHandshake)
		}
	}
	topology, scope, _ := flessTopology(spec.Config.Raw)
	relay, _ := parseFlessRelay(spec)
	if topology == "asymmetric" && (relay == nil || relay.Role == "owner") {
		a.asymmetric, err = flesswire.NewAsymmetricServer(ctx, flesswire.AsymmetricServerOptions{
			Scope: scope, Lookup: a.flessPasswordByID, Handle: a.handleFlessLogical,
		})
		if err != nil {
			a.mu.Unlock()
			cancel()
			closeFlessListeners(listeners)
			return err
		}
	}
	if relay != nil {
		if err := a.setupFlessRelay(ctx, scope, relay); err != nil {
			a.mu.Unlock()
			_ = a.Close()
			return err
		}
	}
	a.wg.Add(len(listeners))
	if a.relayListener != nil {
		a.wg.Add(1)
		go a.acceptFlessOwnerRelay()
	}
	a.mu.Unlock()
	a.syncFlessUsers()
	for _, endpoint := range listeners {
		go a.acceptLoop(endpoint)
	}
	go func() { <-ctx.Done(); _ = a.Close() }()
	return nil
}

func (a *flessAdapter) syncFlessUsers() {
	a.updateMu.Lock()
	defer a.updateMu.Unlock()
	a.mu.RLock()
	service := a.service
	users := make([]anytls.User, 0, len(a.users))
	for password := range a.users {
		users = append(users, anytls.User{Name: password, Password: password})
	}
	a.mu.RUnlock()
	if service != nil {
		service.UpdateUsers(users)
	}
}

func (a *flessAdapter) AddUsers(users []core.User) error    { return a.putUsers(users, false) }
func (a *flessAdapter) UpsertUsers(users []core.User) error { return a.putUsers(users, true) }

func (a *flessAdapter) putUsers(users []core.User, replace bool) error {
	ids := make(map[int64]bool, len(users))
	passwords := make(map[string]bool, len(users))
	for _, user := range users {
		if user.ID <= 0 || user.UUID == "" || ids[user.ID] || passwords[user.UUID] {
			return errors.New("fless 用户标识或凭据为空、重复")
		}
		ids[user.ID], passwords[user.UUID] = true, true
	}
	// 用户发布、AnyTLS凭据更新与撤销作为一批串行执行，避免旧撤销越过下一批更新。
	a.usersMu.Lock()
	defer a.usersMu.Unlock()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return net.ErrClosed
	}
	byID := make(map[int64]string, len(a.users))
	for password, user := range a.users {
		byID[user.ID] = password
	}
	for _, user := range users {
		owner, exists := a.users[user.UUID]
		oldPassword, known := byID[user.ID]
		if (exists && owner.ID != user.ID) || (!replace && known && oldPassword != user.UUID) {
			a.mu.Unlock()
			return errors.New("fless 用户凭据归属冲突")
		}
	}
	var revoked []int64
	for _, user := range users {
		if oldPassword, exists := byID[user.ID]; exists && oldPassword != user.UUID {
			delete(a.users, oldPassword)
			revoked = append(revoked, user.ID)
		}
		if _, exists := a.users[user.UUID]; replace || !exists {
			a.users[user.UUID] = user
		}
	}
	a.mu.Unlock()
	a.syncFlessUsers()
	a.revokeFlessUsers(revoked)
	return nil
}

func (a *flessAdapter) DelUsers(passwords []string) error {
	a.usersMu.Lock()
	defer a.usersMu.Unlock()
	a.mu.Lock()
	var removed []int64
	for _, password := range passwords {
		if user, exists := a.users[password]; exists {
			removed = append(removed, user.ID)
			delete(a.users, password)
			a.limiters.Remove(user.ID)
		}
	}
	a.mu.Unlock()
	a.syncFlessUsers()
	a.revokeFlessUsers(removed)
	return nil
}

func (a *flessAdapter) SnapshotTraffic() ([]core.UserTraffic, error) {
	return a.sessions.snapshot(), nil
}
func (a *flessAdapter) deviceTracker() *onlineDevices   { return &a.online }
func (a *flessAdapter) OnlineIPs() map[int64][]string   { return a.online.snapshot() }
func (a *flessAdapter) userSessionTable() *userSessions { return &a.sessions }

func (a *flessAdapter) acceptLoop(endpoint flessListener) {
	defer a.wg.Done()
	runAcceptLoop(a.ctx.Done(), endpoint.listener.Accept, func(conn net.Conn) {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			_ = conn.Close()
			return
		}
		a.active[conn] = struct{}{}
		a.wg.Add(1)
		a.mu.Unlock()
		slot, _ := a.preauth.register(conn)
		goGuardedConn(conn, func() { a.handleAccepted(conn, endpoint.carrier, slot) })
	})
}

type (
	flessOuterKey   struct{}
	flessPreauthKey struct{}
)

func (a *flessAdapter) handleAccepted(raw net.Conn, carrier string, slot *slotEntry) {
	defer a.wg.Done()
	defer a.preauth.unregister(slot)
	transferred := false
	defer func() {
		if !transferred {
			_ = raw.Close()
		}
	}()
	defer func() { a.mu.Lock(); delete(a.active, raw); a.mu.Unlock() }()
	conn, err := flesswire.ServerCarrier(a.ctx, raw, carrier)
	if err != nil {
		a.connErr.conn(StageSession, raw, err)
		return
	}
	if a.entryRelay != nil {
		// 入口看不到票据：owner 回出准入应答时归还名额，已在收发数据的转交会话不会再被挤掉。
		if err := a.entryRelay.Forward(a.ctx, conn, func() { a.preauth.unregister(slot) }); err != nil {
			a.connErr.conn(StageSession, raw, err)
		}
		return
	}
	if a.asymmetric != nil {
		if err := a.asymmetric.ServePath(a.ctx, conn); err != nil {
			a.connErr.conn(StageSession, raw, err)
		} else {
			transferred = true
		}
		return
	}
	// 首个目标子流建立后由 handler 清掉认证截止；空闲未认证连接不能永远占名额。
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	ctx := context.WithValue(context.WithValue(a.ctx, flessOuterKey{}, conn), flessPreauthKey{}, slot)
	if err := a.service.NewConnection(ctx, conn, M.SocksaddrFromNet(raw.RemoteAddr()).Unwrap(), nil); err != nil {
		a.connErr.conn(StageSession, raw, err)
	}
}

func (a *flessAdapter) Close() error {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		cancel, listeners := a.cancel, a.listeners
		active := make([]net.Conn, 0, len(a.active))
		for conn := range a.active {
			active = append(active, conn)
		}
		a.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		closeFlessListeners(listeners)
		if a.relayListener != nil {
			_ = a.relayListener.Close()
		}
		if a.entryRelay != nil {
			_ = a.entryRelay.Close()
		}
		if a.ownerRelay != nil {
			_ = a.ownerRelay.Close()
		}
		for _, conn := range active {
			_ = conn.Close()
		}
		if a.asymmetric != nil {
			_ = a.asymmetric.Close()
		}
	})
	a.wg.Wait()
	return nil
}

func (a *flessAdapter) lookupFlessUser(password string) (core.User, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	user, ok := a.users[password]
	return user, ok
}

// ShareLimiters 让本入站与同一面板的其它入站共用按用户限速的令牌桶（limiterSharer）。
func (a *flessAdapter) ShareLimiters(p *core.SpeedLimiters, nodeCapKbps int) {
	a.limiters.Share(p, nodeCapKbps)
}
