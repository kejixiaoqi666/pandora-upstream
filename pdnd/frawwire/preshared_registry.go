package frawwire

import (
	"context"
	"crypto/sha256"
	"net"
	"sync"
	"time"
)

const (
	presharedRegistryMax   = 1024
	presharedActiveMax     = 128
	presharedActivePerUser = 4
)

// PresharedRegistry是宿主的一份准备表；用户凭据仍由lookup实时提供，不另建授权来源。
// 改凭据/删用户之后宿主须调用Revoke；不能持有lookup需要的用户表锁调用本表。
type PresharedRegistry struct {
	ctx      context.Context
	cancel   context.CancelFunc
	scope    string
	lookup   func(string) (string, bool)
	mu       sync.Mutex
	entries  map[string]*presharedEntry
	perUser  map[string]int
	active   int
	revision uint64
	closed   bool
	wg       sync.WaitGroup
	once     sync.Once
}

type presharedEntry struct {
	user       string
	credential [32]byte
	expires    time.Time
	cancel     context.CancelFunc
	peer       *PresharedPeer
	active     bool
	used       bool
}

func NewPresharedRegistry(parent context.Context, scope string, lookup func(string) (string, bool)) (*PresharedRegistry, error) {
	if parent == nil || !validPresharedID(scope) || lookup == nil {
		return nil, errSignal
	}
	ctx, cancel := context.WithCancel(parent)
	r := &PresharedRegistry{ctx: ctx, cancel: cancel, scope: scope, lookup: lookup, entries: make(map[string]*presharedEntry), perUser: make(map[string]int)}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				r.mu.Lock()
				r.sweepLocked(now)
				r.mu.Unlock()
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { <-ctx.Done(); _ = r.Close() }()
	return r, nil
}

// Prepare不接受调用方口令；先预留名额，再在锁外收集真实候选，关闭/撤销会中断准备。
// session在整个scope内唯一，结束/撤销后仍保留到描述失效，不能换一个对象复用。
func (r *PresharedRegistry) Prepare(request context.Context, user, session, role string, lifetime time.Duration, opts PeerOptions) ([]byte, error) {
	wire, _, err := r.PreparePeer(request, user, session, role, lifetime, opts)
	return wire, err
}

// PreparePeer同时交出生命周期句柄，供宿主将准备中的传输计入统一名额。
// 关闭句柄会退休本记录，描述依旧只能通过Start消费一次。
func (r *PresharedRegistry) PreparePeer(request context.Context, user, session, role string, lifetime time.Duration, opts PeerOptions) ([]byte, *Peer, error) {
	if request == nil || request.Err() != nil || !validPresharedID(session) || lifetime < time.Second || lifetime > 5*time.Minute || lifetime%time.Second != 0 {
		return nil, nil, errSignal
	}
	r.mu.Lock()
	revision := r.revision
	r.mu.Unlock()
	password, ok := r.lookup(user)
	// HTTPS分发认证与候选收集之间可能换凭据；只允许本次认证的同一份凭据。
	_, authenticated := request.Value(signalCredentialKey{}).([32]byte)
	if !ok || password == "" || authenticated && !SignalCredentialMatches(request, password) {
		return nil, nil, errSignal
	}
	ctx, cancel := context.WithCancel(r.ctx)
	entry := &presharedEntry{user: user, credential: sha256.Sum256([]byte(password)), expires: time.Now().Add(lifetime), cancel: cancel, active: true}
	r.mu.Lock()
	r.sweepLocked(time.Now())
	if r.closed || revision != r.revision || len(r.entries) >= presharedRegistryMax || r.active >= presharedActiveMax || r.perUser[user] >= presharedActivePerUser || r.entries[session] != nil {
		r.mu.Unlock()
		cancel()
		return nil, nil, errSignal
	}
	r.entries[session] = entry
	r.active++
	r.perUser[user]++
	r.wg.Add(1)
	r.mu.Unlock()
	defer r.wg.Done()
	// 请求仅控制准备操作，描述发布后由registry生命周期拥有Peer。
	stopRequest := context.AfterFunc(request, cancel)
	peer, err := PreparePreshared(ctx, PresharedOptions{PeerOptions: opts, Scope: r.scope, User: user, Session: session, Role: role, Password: password, Lifetime: lifetime})
	stopped := stopRequest()
	current, valid := r.lookup(user)
	r.mu.Lock()
	if err != nil || !stopped || request.Err() != nil || r.closed || !entry.active || !valid || sha256.Sum256([]byte(current)) != entry.credential {
		r.retireLocked(entry)
		r.mu.Unlock()
		cancel()
		if peer != nil {
			_ = peer.Close()
		}
		return nil, nil, errSignal
	}
	entry.peer = peer
	// 墓碑不能在真实描述到期之前移除，即使候选收集花了一段时间。
	entry.expires = time.Unix(peer.local.ExpiresAt, 0)
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		<-peer.Peer().Done()
		_ = peer.Close()
		r.mu.Lock()
		r.retireLocked(entry)
		r.mu.Unlock()
	}()
	return peer.Description(), peer.Peer(), nil
}

// StartWithSetup验证并原子消费描述后，在任何网络握手之前绑定处理器并登记宿主会话。
// setup失败或进入握手后失败均关闭Peer，不恢复已消费资格；回调不在registry锁内运行。
func (r *PresharedRegistry) StartWithSetup(request context.Context, user, session string, remote []byte, handle func(context.Context, net.Conn), setup func(*Peer) error) (*Peer, error) {
	return r.start(request, user, session, remote, handle, setup)
}

func (r *PresharedRegistry) Start(request context.Context, user, session string, remote []byte) (*Peer, error) {
	return r.start(request, user, session, remote, nil, nil)
}

func (r *PresharedRegistry) start(request context.Context, user, session string, remote []byte, handle func(context.Context, net.Conn), setup func(*Peer) error) (*Peer, error) {
	if request == nil {
		return nil, errSignal
	}
	if err := request.Err(); err != nil {
		return nil, err
	}
	password, valid := r.lookup(user)
	r.mu.Lock()
	entry := r.entries[session]
	if r.closed || entry == nil || entry.user != user || !entry.active || entry.used || entry.peer == nil || !time.Now().Before(entry.expires) || !valid || sha256.Sum256([]byte(password)) != entry.credential {
		r.mu.Unlock()
		return nil, errSignal
	}
	peer := entry.peer
	// 验证错误描述不消耗合法准备资格，也不在持锁期间执行网络I/O。
	params, err := DecodePreshared(remote, password, time.Now(), peer.allow)
	if err != nil || params.Scope != r.scope || params.User != user || params.Session != session || params.Role == peer.local.Role {
		r.mu.Unlock()
		return nil, errSignal
	}
	if err := request.Err(); err != nil {
		r.mu.Unlock()
		return nil, err
	}
	entry.used = true
	r.wg.Add(1)
	r.mu.Unlock()
	defer r.wg.Done()
	if handle != nil {
		if err := peer.bindHandler(handle); err != nil {
			_ = peer.Close()
			return nil, err
		}
	}
	if setup != nil {
		if err := setup(peer.Peer()); err != nil {
			_ = peer.Close()
			return nil, err
		}
	}
	if err := peer.Start(request, remote); err != nil {
		_ = peer.Close()
		return nil, err
	}
	r.mu.Lock()
	active := entry.active && !r.closed
	r.mu.Unlock()
	if !active || peer.Peer().ctx.Err() != nil {
		_ = peer.Close()
		return nil, errSignal
	}
	return peer.Peer(), nil
}

func (r *PresharedRegistry) retireLocked(entry *presharedEntry) *PresharedPeer {
	if !entry.active {
		return nil
	}
	entry.active = false
	r.active--
	r.perUser[entry.user]--
	if r.perUser[entry.user] == 0 {
		delete(r.perUser, entry.user)
	}
	entry.cancel()
	peer := entry.peer
	// 结束记录只保留失效时间；关闭工作在锁外完成，不把整个传输和凭据留到墓碑过期。
	entry.peer, entry.cancel = nil, nil
	entry.credential, entry.user = [32]byte{}, ""
	return peer
}

func (r *PresharedRegistry) sweepLocked(now time.Time) {
	for session, entry := range r.entries {
		if !entry.active && !now.Before(entry.expires) {
			delete(r.entries, session)
		}
	}
}

// Watch reports whether a prepared session is no longer active. Missing sessions are closed.
func (r *PresharedRegistry) Watch(user, session string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return true, nil
	}
	entry := r.entries[session]
	return entry == nil || entry.user != user || !entry.active, nil
}

func (r *PresharedRegistry) Revoke(user string) {
	r.mu.Lock()
	// 常数空间纪元挡住查凭据期间的撤销竞态；其它用户的在途准备保守拒绝一次。
	r.revision++
	if r.revision == 0 {
		r.closed = true
		r.cancel()
	}
	var peers []*PresharedPeer
	for _, entry := range r.entries {
		if entry.user == user && entry.active {
			if peer := r.retireLocked(entry); peer != nil {
				peers = append(peers, peer)
			}
		}
	}
	r.mu.Unlock()
	for _, peer := range peers {
		_ = peer.Close()
	}
}

func (r *PresharedRegistry) Close() error {
	r.once.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.cancel()
		var peers []*PresharedPeer
		for _, entry := range r.entries {
			if peer := r.retireLocked(entry); peer != nil {
				peers = append(peers, peer)
			}
		}
		clear(r.entries)
		r.mu.Unlock()
		for _, peer := range peers {
			_ = peer.Close()
		}
	})
	r.wg.Wait()
	return nil
}
