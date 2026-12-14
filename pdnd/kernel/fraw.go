package kernel

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/core"
	"github.com/aegispanel/nodeagent/frawwire"
	"github.com/aegispanel/nodeagent/internal/handoff"
	"github.com/aegispanel/nodeagent/kernel/base"
	"github.com/pion/transport/v5"
	"github.com/pion/transport/v5/stdnet"
)

// Fraw 入站（动态 DataChannel）。2026-11-15 起在默认入站注册表（adapter_registry.go）与
// 能力矩阵（nodeapi/protocols）里；面板按 proto_fraw_v1 能力决定投不投放。
type frawAdapter struct {
	mu        sync.RWMutex
	usersMu   sync.Mutex
	spec      InboundSpec
	users     map[string]core.User
	peers     map[*frawwire.Peer]struct{}
	preshared *frawwire.PresharedRegistry
	preparing int
	ctx       context.Context
	cancel    context.CancelFunc
	listener  net.Listener
	server    *http.Server
	plane     DataPlane
	network   transport.Net
	allowIP   func(net.IP) bool
	allowPeer func(net.IP) bool
	closed    bool
	closeOnce sync.Once
	wg        sync.WaitGroup
	connErr   connErrorReporter
	sessions  userSessions
	online    onlineDevices
	limiters  core.SpeedLimiters
	udpQuota  udpSessionQuota
}

var _ Adapter = (*frawAdapter)(nil)

func newFrawAdapter(spec InboundSpec) (Adapter, error) {
	return &frawAdapter{spec: spec, users: make(map[string]core.User), peers: make(map[*frawwire.Peer]struct{})}, nil
}

func (a *frawAdapter) Protocol() string { return "fraw" }

func (a *frawAdapter) Validate(spec InboundSpec) error {
	if spec.Config.Protocol != "fraw" || spec.Config.Port < 1 || spec.Config.Port > 65535 {
		return errors.New("fraw 协议或端口不合法")
	}
	allowed := map[string]bool{"wire_version": true, "mode": true, "tls": true, "cert_mode": true, "network": true,
		"cert_identifier": true, "cert_path": true, "key_path": true, "cert_pem": true, "key_pem": true,
		"cert_challenge": true, "dns_provider": true, "dns_env": true}
	for key := range spec.Config.Raw {
		if !allowed[key] && !base.IsConfigEnvelopeKey(key) {
			return errors.New("fraw 配置含未支持字段")
		}
	}
	// 面板配置文档带 network（信令端口只走 TCP）；别的取值拒绝。
	if network, exists := spec.Config.Raw["network"]; exists && network != "tcp" {
		return errors.New("fraw 的信令端口只走 TCP")
	}
	v, ok := base.RawInt(spec.Config.Raw["wire_version"])
	mode, validMode := spec.Config.Raw["mode"].(string)
	tlsEnabled, validTLS := spec.Config.Raw["tls"].(bool)
	if !ok || v != 1 || !validMode || (mode != "datachannel" && mode != "media") || !validTLS || !tlsEnabled {
		return errors.New("fraw 当前需要 wire_version=1、mode=datachannel 或 media 与 TLS")
	}
	return checkInboundCertificate(spec.Config.Raw)
}

// media 模式（docs/protocols/fraw.md 5.2）只接 SDP 信令的媒体 Peer；同一入站不混跑两种承载，预共享在此模式下拒绝。
func (a *frawAdapter) media() bool {
	mode, _ := a.spec.Config.Raw["mode"].(string)
	return mode == "media"
}

func (a *frawAdapter) Start(parent context.Context, spec InboundSpec, hooks AdapterHooks) error {
	if err := a.Validate(spec); err != nil {
		return err
	}
	if parent == nil || hooks.DataPlane == nil {
		return errors.New("fraw 缺少上下文或数据面")
	}
	certificate, err := inboundCertificate(spec.Config.Raw, hooks)
	if err != nil {
		return err
	}
	network, err := stdnet.NewNet()
	if err != nil {
		return err
	}
	host := spec.Config.Listen
	if host == "" {
		host = "0.0.0.0"
	}
	listener, err := handoff.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(spec.Config.Port)))
	if err != nil {
		return err
	}
	config := &tls.Config{GetCertificate: certificate, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}}
	listener = tls.NewListener(listener, config)
	// 服务端节点不处在客户端 VPN 内；客户端的 WebRTC 网络必须单独注入受保护实现。
	return a.startOn(parent, spec, hooks, listener, network, frawPublicCandidate, frawPublicCandidate)
}

func frawPublicCandidate(ip net.IP) bool {
	return ip != nil && !ip.IsUnspecified() && !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() && !ip.IsMulticast()
}

type frawSourceKey struct{}

func (a *frawAdapter) startOn(parent context.Context, spec InboundSpec, hooks AdapterHooks, listener net.Listener, network transport.Net, allowLocal, allowRemote func(net.IP) bool) error {
	if parent == nil || hooks.DataPlane == nil || network == nil || allowLocal == nil || allowRemote == nil {
		_ = listener.Close()
		return errors.New("fraw 缺少运行能力")
	}
	ctx, cancel := context.WithCancel(parent)
	a.mu.Lock()
	if a.closed || a.listener != nil {
		a.mu.Unlock()
		cancel()
		_ = listener.Close()
		return errors.New("fraw 已启动或关闭")
	}
	a.spec, a.ctx, a.cancel, a.listener, a.plane, a.network = spec, ctx, cancel, listener, hooks.DataPlane, network
	a.allowIP, a.allowPeer = allowLocal, allowRemote
	a.connErr = newConnErrorReporter(hooks, spec, "fraw")
	signal := frawwire.NewSignalHandler(a.signalUser, a.acceptOffer)
	preshared := frawwire.NewPresharedHandler(a.signalUser, a.prepareFrawDescription, a.startFrawDescription)
	preshared.SetWatch(a.watchFrawDescription)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			http.NotFound(w, r)
			return
		}
		a.wg.Add(1)
		a.mu.Unlock()
		defer a.wg.Done()
		// 只接受 socket 观察到的来源，不信任 X-Forwarded-For 或 SDP 自报地址。
		r = r.WithContext(context.WithValue(r.Context(), frawSourceKey{}, r.RemoteAddr))
		if strings.HasPrefix(r.URL.Path, "/preshared/") {
			preshared.ServeHTTP(w, r)
		} else {
			signal.ServeHTTP(w, r)
		}
	})
	server := newInboundHTTPServer(handler, 16<<10)
	server.ReadTimeout, server.WriteTimeout = 20*time.Second, 20*time.Second
	server.BaseContext = func(net.Listener) context.Context { return ctx }
	server.ErrorLog = inboundHTTPErrorLog(a.connErr)
	a.server = server
	a.wg.Add(1)
	a.mu.Unlock()
	go func() { defer a.wg.Done(); _ = server.Serve(listener) }()
	go func() { <-ctx.Done(); _ = a.Close() }()
	return nil
}

func (a *frawAdapter) signalUser(id string) (string, bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	user, ok := a.users[id]
	return user.UUID, ok && !a.closed
}

func (a *frawAdapter) AddUsers(users []core.User) error    { return a.putFrawUsers(users, false) }
func (a *frawAdapter) UpsertUsers(users []core.User) error { return a.putFrawUsers(users, true) }

func (a *frawAdapter) putFrawUsers(users []core.User, replace bool) error {
	ids := make(map[int64]bool, len(users))
	for _, user := range users {
		if user.ID <= 0 || user.UUID == "" || ids[user.ID] {
			return errors.New("fraw 用户标识或凭据为空、重复")
		}
		ids[user.ID] = true
	}
	a.usersMu.Lock()
	defer a.usersMu.Unlock()
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return net.ErrClosed
	}
	var revoked []int64
	for _, user := range users {
		id := strconv.FormatInt(user.ID, 10)
		if old, exists := a.users[id]; replace || !exists {
			if exists && old.UUID != user.UUID {
				revoked = append(revoked, old.ID)
			}
			a.users[id] = user
		}
	}
	registry := a.preshared
	a.mu.Unlock()
	for _, id := range revoked {
		if registry != nil {
			registry.Revoke(strconv.FormatInt(id, 10))
		}
	}
	a.sessions.revoke(revoked)
	return nil
}

func (a *frawAdapter) DelUsers(passwords []string) error {
	a.usersMu.Lock()
	defer a.usersMu.Unlock()
	wanted := make(map[string]bool, len(passwords))
	for _, password := range passwords {
		wanted[password] = true
	}
	a.mu.Lock()
	var removed []int64
	for id, user := range a.users {
		if wanted[user.UUID] {
			delete(a.users, id)
			removed = append(removed, user.ID)
			a.limiters.Remove(user.ID)
		}
	}
	registry := a.preshared
	a.mu.Unlock()
	for _, id := range removed {
		if registry != nil {
			registry.Revoke(strconv.FormatInt(id, 10))
		}
	}
	a.sessions.revoke(removed)
	return nil
}

func (a *frawAdapter) SnapshotTraffic() ([]core.UserTraffic, error) {
	return a.sessions.snapshot(), nil
}
func (a *frawAdapter) deviceTracker() *onlineDevices   { return &a.online }
func (a *frawAdapter) OnlineIPs() map[int64][]string   { return a.online.snapshot() }
func (a *frawAdapter) userSessionTable() *userSessions { return &a.sessions }

func (a *frawAdapter) Close() error {
	a.closeOnce.Do(func() {
		a.mu.Lock()
		a.closed = true
		cancel, server := a.cancel, a.server
		peers := make([]*frawwire.Peer, 0, len(a.peers))
		for p := range a.peers {
			peers = append(peers, p)
		}
		a.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if server != nil {
			_ = server.Close()
		}
		for _, p := range peers {
			_ = p.Close()
		}
		a.mu.Lock()
		registry := a.preshared
		a.mu.Unlock()
		if registry != nil {
			_ = registry.Close()
		}
	})
	a.wg.Wait()
	return nil
}

// ShareLimiters 让本入站与同一面板的其它入站共用按用户限速的令牌桶（limiterSharer）。
func (a *frawAdapter) ShareLimiters(p *core.SpeedLimiters, nodeCapKbps int) {
	a.limiters.Share(p, nodeCapKbps)
}
