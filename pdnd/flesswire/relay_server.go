package flesswire

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"time"
)

// OwnerRelay只接收受信入口交来的方向流；票据、用户撤销及计量仍由原owner拥有。
// 宿主提供专用内部listener，不能把本入口暴露成普通用户协议或复用面板节点证书。
type OwnerRelay struct {
	ctx    context.Context
	cancel context.CancelFunc
	owner  *AsymmetricServer
	tls    *tls.Config
	mu     sync.Mutex
	active map[*ownerRelayConn]struct{} // 含握手中、未准入的，Close 时一并关
	// established 是 active 里已准入（回出 {1,0}、交给 owner）的条数（ownerRelayMax 管它）。
	established int
	closed      bool
	wg          sync.WaitGroup
	once        sync.Once
}

func NewOwnerRelay(parent context.Context, owner *AsymmetricServer, security RelaySecurity) (*OwnerRelay, error) {
	if parent == nil || owner == nil || owner.ctx.Err() != nil {
		return nil, errRelay
	}
	cfg, err := relayTLSConfig(security, true)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	r := &OwnerRelay{ctx: ctx, cancel: cancel, owner: owner, tls: cfg, active: make(map[*ownerRelayConn]struct{})}
	go func() { <-ctx.Done(); _ = r.Close() }()
	return r, nil
}

// ownerRelayMax 是已准入（owner 回出 {1,0}）的转交路径上限。准入之前不算在内，由宿主分两段按来源限
// （同源上限、满了踢最老的）：mTLS 握完之前按对端地址，握完、读到转交头之后按转交头里的原始来源。
// 不带凭据的连接与经入口转来、不发票据的空连接都只能占这两段名额，挤不掉已准入的路径；
// 也不靠把这个数调大来补：入口一多，它总会小于各入口认证前名额之和。
const ownerRelayMax = 512

// OwnerRelayHooks 是宿主管名额的两个时点，字段都可为 nil。
type OwnerRelayHooks struct {
	// Handshaked 在 mTLS 握完时调用一次：宿主借它归还握手阶段的名额。
	Handshaked func()
	// Pending 在读到转交头之后、方向握手之前调用一次，conn.RemoteAddr() 是转交头里的原始来源：宿主按它占
	// 未准入的名额（满了踢最老的，即关掉 conn）。返回的函数（可为 nil）在准入成功或失败时调用一次，归还名额。
	Pending func(conn net.Conn) (release func())
}

// ServeConn成功后连接归owner；请求只控制认证阶段，不能随一次接客上下文结束而断流。
func (r *OwnerRelay) ServeConn(request context.Context, raw net.Conn, hooks OwnerRelayHooks) error {
	if raw == nil {
		return errRelay
	}
	if request == nil {
		_ = raw.Close()
		return errRelay
	}
	conn := &ownerRelayConn{Conn: tls.Server(raw, r.tls), owner: r}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		_ = raw.Close()
		return errRelay
	}
	r.active[conn] = struct{}{}
	r.wg.Add(1)
	r.mu.Unlock()
	defer r.wg.Done()
	owned := false
	defer func() {
		if !owned {
			_ = conn.Close()
		}
	}()
	ctx, cancel := context.WithTimeout(request, 10*time.Second)
	stopLife := context.AfterFunc(r.ctx, cancel)
	stopped := make(chan struct{})
	stopIO := context.AfterFunc(ctx, func() { _ = raw.Close(); close(stopped) })
	defer func() {
		if !stopIO() {
			<-stopped
		}
		stopLife()
		cancel()
	}()
	deadline, _ := ctx.Deadline()
	_ = raw.SetDeadline(deadline)
	if err := conn.Conn.(*tls.Conn).HandshakeContext(ctx); err != nil {
		return errRelay
	}
	if hooks.Handshaked != nil {
		hooks.Handshaked()
	}
	source, err := readRelayHeader(conn, r.owner.owner.scope)
	if err != nil {
		return errRelay
	}
	path := &relaySourceConn{Conn: conn, source: source}
	var release func()
	if hooks.Pending != nil {
		release = hooks.Pending(path)
	}
	err = r.owner.ServePath(ctx, path)
	if release != nil {
		release()
	}
	if err != nil {
		return errRelay
	}
	// 已回出 {1,0}、路径交给了 owner，这时才计入 ownerRelayMax；超了关掉这条路径（owner 按断路处理）。
	// owner 可能已经先关了它（不在 active 里）：那就不计，免得 established 只增不减。
	r.mu.Lock()
	if _, live := r.active[conn]; live {
		if r.established >= ownerRelayMax {
			r.mu.Unlock()
			return errRelay
		}
		r.established++
		conn.counted = true
	}
	r.mu.Unlock()
	owned = true
	return nil
}

func (r *OwnerRelay) Close() error {
	r.once.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.cancel()
		active := make([]*ownerRelayConn, 0, len(r.active))
		for conn := range r.active {
			active = append(active, conn)
		}
		r.mu.Unlock()
		for _, conn := range active {
			_ = conn.Close()
		}
	})
	r.wg.Wait()
	return nil
}

type ownerRelayConn struct {
	net.Conn
	owner   *OwnerRelay
	once    sync.Once
	counted bool // 已计入 owner.established（owner.mu 保护）
}

func (c *ownerRelayConn) Close() error {
	var err error
	c.once.Do(func() {
		// 物理路径关闭不是逻辑FIN；先关底层socket，避免close_notify等待不读的入口。
		if conn, ok := c.Conn.(*tls.Conn); ok {
			_ = conn.NetConn().Close()
		}
		err = c.Conn.Close()
		c.owner.mu.Lock()
		delete(c.owner.active, c)
		if c.counted {
			c.owner.established--
		}
		c.owner.mu.Unlock()
	})
	return err
}
