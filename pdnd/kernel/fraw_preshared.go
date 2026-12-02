package kernel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/aegispanel/nodeagent/frawwire"
	M "github.com/sagernet/sing/common/metadata"
)

type frawPresharedLease struct {
	peer  *frawwire.Peer
	close func()
	once  sync.Once
}

func (l *frawPresharedLease) Close() error {
	l.once.Do(func() {
		l.close()
		_ = l.peer.Close()
	})
	return nil
}

func (a *frawAdapter) prepareFrawDescription(ctx context.Context, user, session string) ([]byte, error) {
	// 认证快照还会在registry实际读取凭据时复核；不能持用户批次锁收集候选，阻塞撤销。
	password, active := a.signalUser(user)
	if !active || !frawwire.SignalCredentialMatches(ctx, password) {
		return nil, errSessionRevoked
	}
	return a.PreparePreshared(ctx, user, session, "controlled", time.Minute)
}

func (a *frawAdapter) watchFrawDescription(_ context.Context, user, session string) (bool, error) {
	registry, err := a.ensurePreshared()
	if err != nil {
		return true, err
	}
	return registry.Watch(user, session)
}

func (a *frawAdapter) startFrawDescription(ctx context.Context, user, session string, remote []byte) error {
	password, active := a.signalUser(user)
	if !active || !frawwire.SignalCredentialMatches(ctx, password) {
		return errSessionRevoked
	}
	source, _ := ctx.Value(frawSourceKey{}).(string)
	address := M.ParseSocksaddr(source).Unwrap()
	if !address.IsIP() || address.Port == 0 {
		return errors.New("fraw 缺少socket来源")
	}
	_, err := a.StartPreshared(ctx, user, session, remote, address.TCPAddr())
	return err
}

func frawPresharedScope(tag string) string {
	key := sha256.Sum256([]byte("pandora/fraw/scope/v1\x00" + tag))
	return hex.EncodeToString(key[:16])
}

func (a *frawAdapter) ensurePreshared() (*frawwire.PresharedRegistry, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.ctx == nil || a.ctx.Err() != nil || a.spec.Config.Tag == "" {
		return nil, errors.New("fraw 预共享尚未启动或已经关闭")
	}
	if a.preshared == nil {
		registry, err := frawwire.NewPresharedRegistry(a.ctx, frawPresharedScope(a.spec.Config.Tag), a.signalUser)
		if err != nil {
			return nil, err
		}
		a.preshared = registry
	}
	return a.preshared, nil
}

// PreparePreshared为可信分发通道准备短期单次描述；准备和动态Peer共用128个名额。
func (a *frawAdapter) PreparePreshared(request context.Context, user, session, role string, lifetime time.Duration) ([]byte, error) {
	a.mu.Lock()
	if a.closed || a.ctx == nil || len(a.peers)+a.preparing >= 128 {
		a.mu.Unlock()
		return nil, errors.New("fraw session refused")
	}
	a.preparing++
	a.wg.Add(1)
	network, allowIP, allowPeer, media := a.network, a.allowIP, a.allowPeer, a.media()
	a.mu.Unlock()
	defer a.wg.Done()
	defer func() { a.mu.Lock(); a.preparing--; a.mu.Unlock() }()
	registry, err := a.ensurePreshared()
	if err != nil {
		return nil, err
	}
	wire, peer, err := registry.PreparePeer(request, user, session, role, lifetime, frawwire.PeerOptions{
		Network: network, AllowIP: allowIP, AllowRemoteIP: allowPeer, Media: media, IdleTimeout: frawServerPeerIdle,
	})
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		_ = peer.Close()
		return nil, net.ErrClosed
	}
	a.peers[peer] = struct{}{}
	a.wg.Add(1)
	a.mu.Unlock()
	go func() {
		defer a.wg.Done()
		<-peer.Done()
		_ = peer.Close()
		a.mu.Lock()
		delete(a.peers, peer)
		a.mu.Unlock()
	}()
	return wire, nil
}

// StartPreshared的source必须由可信分发入口从请求socket取得，不信任候选自报地址。
// setup在首个通道可用之前登记撤销对象，关闭等待整个在途Start及其生命周期。
func (a *frawAdapter) StartPreshared(request context.Context, user, session string, remote []byte, source net.Addr) (*frawwire.Peer, error) {
	if request == nil || source == nil {
		return nil, errors.New("fraw 预共享请求缺少来源")
	}
	address := M.ParseSocksaddr(source.String()).Unwrap()
	if !address.IsIP() || address.Addr.IsUnspecified() || address.Port == 0 {
		return nil, errors.New("fraw 预共享来源不是有效IP端点")
	}
	epoch := a.sessions.epoch()
	a.mu.Lock()
	current, active := a.users[user]
	if a.closed || !active {
		a.mu.Unlock()
		return nil, errSessionRevoked
	}
	a.wg.Add(1)
	a.mu.Unlock()
	defer a.wg.Done()
	registry, err := a.ensurePreshared()
	if err != nil {
		return nil, err
	}
	handle := func(ctx context.Context, conn net.Conn) { a.handleFrawStream(ctx, conn, current, address) }
	setup := func(peer *frawwire.Peer) error {
		a.mu.Lock()
		latest, active := a.users[user]
		if a.closed || !active || latest.UUID != current.UUID {
			a.mu.Unlock()
			return errSessionRevoked
		}
		if !a.online.enter(current, address.AddrString()) {
			a.mu.Unlock()
			return errors.New("fraw device limit")
		}
		lease := &frawPresharedLease{peer: peer}
		lease.close = func() {
			a.online.leave(current, address.AddrString())
			a.mu.Lock()
			delete(a.peers, peer)
			a.mu.Unlock()
		}
		sess := a.sessions.open(current, epoch, lease)
		if sess == nil {
			a.mu.Unlock()
			_ = lease.Close()
			return errSessionRevoked
		}
		a.wg.Add(1)
		a.mu.Unlock()
		go func() {
			defer a.wg.Done()
			<-peer.Done()
			_ = lease.Close()
			sess.close()
		}()
		return nil
	}
	return registry.StartWithSetup(request, user, session, remote, handle, setup)
}
